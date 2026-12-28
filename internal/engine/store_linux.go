// Package engine manages an on-disk image store and daemonless containers.
package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sinxy-sai/Caskern/internal/registry"
	"golang.org/x/sys/unix"
)

type Engine struct{ home string }

type Image struct {
	Name    string          `json:"name"`
	ID      string          `json:"id"`
	Digest  string          `json:"digest,omitempty"`
	Size    int64           `json:"size"`
	Created time.Time       `json:"created"`
	Config  registry.Config `json:"config"`
}

type Container struct {
	Name       string    `json:"name"`
	ID         string    `json:"id"`
	Image      string    `json:"image"`
	ImageID    string    `json:"imageID"`
	Command    []string  `json:"command"`
	Env        []string  `json:"env,omitempty"`
	Created    time.Time `json:"created"`
	Started    time.Time `json:"started"`
	Finished   time.Time `json:"finished"`
	Status     string    `json:"status"`
	PID        int       `json:"pid,omitempty"`
	ProcessKey string    `json:"processKey,omitempty"`
	ExitCode   *int      `json:"exitCode,omitempty"`
	Error      string    `json:"error,omitempty"`
	Memory     int       `json:"memory,omitempty"`
	Pids       int       `json:"pids,omitempty"`
}

type Snapshot struct {
	Images     []Image     `json:"images"`
	Containers []Container `json:"containers"`
}

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)

func Open(home string) (*Engine, error) {
	if os.Geteuid() != 0 {
		return nil, errors.New("Linux root privileges required, run with sudo")
	}
	home = filepath.Clean(home)
	if !filepath.IsAbs(home) || home == "/" || strings.ContainsAny(home, ":,\\\n") {
		return nil, errors.New("invalid CASKERN_HOME path")
	}
	for _, dir := range []string{home, filepath.Join(home, "images"), filepath.Join(home, "containers")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		var stat unix.Stat_t
		if err = unix.Lstat(dir, &stat); err != nil {
			return nil, err
		}
		if !info.IsDir() || stat.Uid != 0 || info.Mode().Perm()&0077 != 0 {
			return nil, fmt.Errorf("%s must be a private root-owned directory (0700)", dir)
		}
	}
	e := &Engine{home: home}
	marker := filepath.Join(home, ".initialized")
	if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
		if _, err = e.Pull(context.Background(), registry.Demo); err != nil {
			return nil, err
		}
		if err = os.WriteFile(marker, nil, 0600); err != nil {
			return nil, err
		}
	}
	return e, nil
}

func newID() string {
	var id [6]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func (e *Engine) lock() (func(), error) {
	f, err := os.OpenFile(filepath.Join(e.home, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

func readJSON(file string, v any) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func writeJSON(file string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".config-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), file)
}

func (e *Engine) imageDir(name string) string {
	return filepath.Join(e.home, "images", fmt.Sprintf("%x", sha256.Sum256([]byte(name))))
}
func (e *Engine) dir(name string) string { return filepath.Join(e.home, "containers", name) }
func (e *Engine) save(c *Container) error {
	return writeJSON(filepath.Join(e.dir(c.Name), "config.json"), c)
}

func (e *Engine) image(name string) (Image, error) {
	var im Image
	err := readJSON(filepath.Join(e.imageDir(name), "config.json"), &im)
	return im, err
}

func (e *Engine) Pull(ctx context.Context, ref string) (Image, error) {
	return e.install(ctx, ref, nil)
}

func (e *Engine) Import(ctx context.Context, ref string, archive io.Reader) (Image, error) {
	if archive == nil {
		return Image{}, errors.New("missing rootfs tar")
	}
	return e.install(ctx, ref, archive)
}

func (e *Engine) install(ctx context.Context, ref string, archive io.Reader) (Image, error) {
	name, err := registry.Normalize(ref)
	if err != nil {
		return Image{}, err
	}
	if im, err := e.image(name); err == nil {
		if archive != nil {
			return Image{}, fmt.Errorf("%s already exists", name)
		}
		return im, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return Image{}, err
	}

	dir, err := os.MkdirTemp(filepath.Join(e.home, "images"), ".install-")
	if err != nil {
		return Image{}, err
	}
	defer os.RemoveAll(dir)
	root := filepath.Join(dir, "rootfs")
	if err = os.Mkdir(root, 0755); err != nil {
		return Image{}, err
	}
	im := Image{Name: name, ID: newID(), Created: time.Now().UTC()}
	var b budget
	switch {
	case archive != nil:
		if name == registry.Demo {
			return Image{}, errors.New("reserved demo image name")
		}
		path := filepath.Join(dir, "rootfs.tar")
		f, err := os.Create(path)
		if err != nil {
			return Image{}, err
		}
		sum := sha256.New()
		n, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(archive, (1<<30)+1))
		closeErr := f.Close()
		if err != nil {
			return Image{}, err
		}
		if closeErr != nil {
			return Image{}, closeErr
		}
		if n > 1<<30 {
			return Image{}, errors.New("archive exceeds 1 GiB")
		}
		if err = b.apply(root, path); err != nil {
			return Image{}, err
		}
		if b.entries == 0 {
			return Image{}, errors.New("empty tar archive")
		}
		if err = os.Remove(path); err != nil {
			return Image{}, err
		}
		im.Digest = "sha256:" + hex.EncodeToString(sum.Sum(nil))
		im.Config.Cmd = []string{"/bin/sh"}
	case name == registry.Demo:
		data, err := os.ReadFile("/proc/self/exe")
		if err != nil {
			return Image{}, err
		}
		if err = os.WriteFile(filepath.Join(root, "hello"), data, 0755); err != nil {
			return Image{}, err
		}
		b.bytes = int64(len(data))
		im.Digest = fmt.Sprintf("sha256:%x", sha256.Sum256(data))
		im.Config.Entrypoint = []string{"/hello"}
	default:
		im.Config, im.Digest, err = registry.Pull(ctx, name, dir, func(file string) error { return b.apply(root, file) })
		if err != nil {
			return Image{}, fmt.Errorf("pull %s: %w", name, err)
		}
	}
	im.Size = b.bytes
	if err = writeJSON(filepath.Join(dir, "config.json"), im); err != nil {
		return Image{}, err
	}
	unlock, err := e.lock()
	if err != nil {
		return Image{}, err
	}
	defer unlock()
	if current, err := e.image(name); err == nil && archive == nil {
		return current, nil
	}
	if err = os.Rename(dir, e.imageDir(name)); err != nil {
		return Image{}, err
	}
	return im, nil
}

func listConfigs[T any](dir string) ([]T, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	values := make([]T, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		var v T
		if err = readJSON(filepath.Join(dir, entry.Name(), "config.json"), &v); err != nil {
			return nil, err
		}
		values = append(values, v)
	}
	return values, nil
}

func (e *Engine) containers() ([]Container, error) {
	cs, err := listConfigs[Container](filepath.Join(e.home, "containers"))
	if err != nil {
		return nil, err
	}
	for i := range cs {
		c := &cs[i]
		if c.Status == "running" && !c.alive() {
			c.Status = "exited"
			c.PID = 0
			c.ProcessKey = ""
			c.Error = "process ended without an exit record"
		}
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].Created.After(cs[j].Created) })
	return cs, nil
}
func (e *Engine) Snapshot() (Snapshot, error) {
	unlock, err := e.lock()
	if err != nil {
		return Snapshot{}, err
	}
	defer unlock()
	images, err := listConfigs[Image](filepath.Join(e.home, "images"))
	if err != nil {
		return Snapshot{}, err
	}
	sort.Slice(images, func(i, j int) bool { return images[i].Created.After(images[j].Created) })
	cs, err := e.containers()
	return Snapshot{images, cs}, err
}

func (e *Engine) lookup(ref string) (Container, error) {
	cs, err := e.containers()
	if err != nil {
		return Container{}, err
	}
	var found []Container
	for _, c := range cs {
		if c.Name == ref {
			return c, nil
		}
		if len(ref) >= 4 && strings.HasPrefix(c.ID, ref) {
			found = append(found, c)
		}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	if len(found) > 1 {
		return Container{}, fmt.Errorf("ambiguous container ID %q", ref)
	}
	return Container{}, fmt.Errorf("container %q not found", ref)
}

func (e *Engine) Inspect(ref string) (Container, error) {
	unlock, err := e.lock()
	if err != nil {
		return Container{}, err
	}
	defer unlock()
	return e.lookup(ref)
}

func (e *Engine) Logs(ref string, limit int64) ([]byte, error) {
	unlock, err := e.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	c, err := e.lookup(ref)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(e.dir(c.Name), "output.log"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if limit > 0 && info.Size() > limit {
		if _, err = f.Seek(-limit, io.SeekEnd); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, logLimit))
}

func (e *Engine) Remove(ref string) error {
	unlock, err := e.lock()
	if err != nil {
		return err
	}
	defer unlock()
	c, err := e.lookup(ref)
	if err != nil {
		return err
	}
	if c.Status == "running" {
		return errors.New("stop the container before removing it")
	}
	return os.RemoveAll(e.dir(c.Name))
}
func (e *Engine) RemoveImage(ref string) error {
	name, err := registry.Normalize(ref)
	if err != nil {
		return err
	}
	unlock, err := e.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if _, err = e.image(name); err != nil {
		return fmt.Errorf("image %s not found", name)
	}
	cs, err := e.containers()
	if err != nil {
		return err
	}
	for _, c := range cs {
		if c.Image == name {
			return fmt.Errorf("image is used by %s", c.Name)
		}
	}
	return os.RemoveAll(e.imageDir(name))
}
