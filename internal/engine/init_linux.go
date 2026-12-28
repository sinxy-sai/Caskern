package engine

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Init runs only as PID 1 in the freshly cloned namespaces. Keep mount and
// credential changes on the same OS thread through execve.
func Init(home, name string) int {
	runtime.LockOSThread()
	if os.Getpid() != 1 || !validName.MatchString(name) {
		return 125
	}
	ack := os.NewFile(3, "startup")
	unix.CloseOnExec(3)
	if err := enter(home, name, ack); err != nil {
		fmt.Fprint(ack, err)
	}
	ack.Close()
	return 125
}

func enter(home, name string, ack *os.File) error {
	e := Engine{home: home}
	dir := e.dir(name)
	var c Container
	if err := readJSON(filepath.Join(dir, "config.json"), &c); err != nil {
		return err
	}
	im, err := e.image(c.Image)
	if err != nil {
		return err
	}
	if im.ID != c.ImageID {
		return errors.New("image identity changed")
	}
	if err = unix.Sethostname([]byte(c.Name)); err != nil {
		return err
	}
	if err = unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("private mounts: %w", err)
	}
	for _, sub := range []string{"upper", "work", "merged"} {
		if err = os.MkdirAll(filepath.Join(dir, sub), 0755); err != nil {
			return err
		}
	}
	merged := filepath.Join(dir, "merged")
	opts := "lowerdir=" + filepath.Join(e.imageDir(c.Image), "rootfs") + ",upperdir=" + filepath.Join(dir, "upper") + ",workdir=" + filepath.Join(dir, "work")
	if err = unix.Mount("overlay", merged, "overlay", unix.MS_NODEV|unix.MS_NOSUID, opts); err != nil {
		return fmt.Errorf("mount overlay (use a Linux filesystem): %w", err)
	}
	if err = os.Chdir(merged); err != nil {
		return err
	}
	if err = unix.PivotRoot(".", "."); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err = unix.Unmount(".", unix.MNT_DETACH); err != nil {
		return err
	}
	if err = os.Chdir("/"); err != nil {
		return err
	}

	if err = mountSystem(); err != nil {
		return fmt.Errorf("container mounts: %w", err)
	}
	os.Clearenv()
	_ = os.Setenv("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	_ = os.Setenv("HOME", "/root")
	for _, env := range [][]string{im.Config.Env, c.Env} {
		for _, pair := range env {
			key, val, ok := strings.Cut(pair, "=")
			if !ok || os.Setenv(key, val) != nil {
				return errors.New("invalid environment variable")
			}
		}
	}
	_ = os.Setenv("HOSTNAME", c.Name)
	if im.Config.WorkingDir != "" {
		if err = os.Chdir(im.Config.WorkingDir); err != nil {
			return err
		}
	}
	if err = restrict(im.Config.User); err != nil {
		return fmt.Errorf("set container credentials: %w", err)
	}
	binary, err := exec.LookPath(c.Command[0])
	if err != nil {
		return err
	}
	// On success close-on-exec closes the pipe. A failed exec appends its
	// error to the marker, and an early crash leaves the pipe empty.
	if _, err = ack.WriteString("exec\n"); err != nil {
		return err
	}
	return unix.Exec(binary, c.Command, os.Environ())
}

func mountSystem() error {
	for _, dir := range []string{"/proc", "/dev", "/sys", "/tmp"} {
		st, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			if err = os.Mkdir(dir, 0755); err != nil {
				return err
			}
			if dir == "/tmp" {
				if err = os.Chmod(dir, 0777|os.ModeSticky); err != nil {
					return err
				}
			}
		} else if err != nil {
			return err
		} else if !st.IsDir() {
			return fmt.Errorf("%s must be a directory", dir)
		}
	}
	const restricted = unix.MS_NOSUID | unix.MS_NOEXEC | unix.MS_NODEV
	if err := unix.Mount("proc", "/proc", "proc", restricted|unix.MS_RDONLY, ""); err != nil {
		return err
	}
	if err := unix.Mount("tmpfs", "/sys", "tmpfs", restricted|unix.MS_RDONLY, "size=4096,mode=0555"); err != nil {
		return err
	}
	if err := unix.Mount("tmpfs", "/dev", "tmpfs", unix.MS_NOSUID|unix.MS_NOEXEC, "size=4m,mode=0755"); err != nil {
		return err
	}
	old := unix.Umask(0)
	defer unix.Umask(old)
	for name, minor := range map[string]uint32{"null": 3, "zero": 5, "full": 7, "random": 8, "urandom": 9} {
		if err := unix.Mknod("/dev/"+name, unix.S_IFCHR|0666, int(unix.Mkdev(1, minor))); err != nil {
			return err
		}
	}
	for sub, target := range map[string]string{"fd": "/proc/self/fd", "stdin": "/proc/self/fd/0", "stdout": "/proc/self/fd/1", "stderr": "/proc/self/fd/2"} {
		if err := os.Symlink(target, "/dev/"+sub); err != nil {
			return err
		}
	}
	if err := os.Mkdir("/dev/shm", 0777|os.ModeSticky); err != nil {
		return err
	}
	return unix.Mount("tmpfs", "/dev/shm", "tmpfs", restricted, "size=32m,mode=1777")
}

func accountID(value, file string) (int, int, error) {
	if value == "" || value == "root" {
		return 0, 0, nil
	}
	n, parseErr := strconv.ParseUint(value, 10, 31)
	if parseErr == nil && file == "/etc/group" {
		return int(n), 0, nil
	}
	var data []byte
	f, err := os.Open(file)
	if err == nil {
		defer f.Close()
		data, err = io.ReadAll(io.LimitReader(f, 4<<20))
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, 0, err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) < 4 || (fields[0] != value && (parseErr != nil || fields[2] != value)) {
			continue
		}
		id, err := strconv.ParseUint(fields[2], 10, 31)
		if err != nil {
			return 0, 0, err
		}
		if file == "/etc/group" {
			return int(id), 0, nil
		}
		group, err := strconv.ParseUint(fields[3], 10, 31)
		if err != nil {
			return 0, 0, err
		}
		if fields[0] != "" && len(fields) > 5 && fields[5] != "" {
			_ = os.Setenv("HOME", fields[5])
		}
		return int(id), int(group), nil
	}
	if parseErr == nil {
		return int(n), int(n), nil
	}
	return 0, 0, fmt.Errorf("unknown account %q", value)
}

func restrict(user string) error {
	login, group, override := strings.Cut(user, ":")
	uid, gid, err := accountID(login, "/etc/passwd")
	if err != nil {
		return err
	}
	if override {
		gid, _, err = accountID(group, "/etc/group")
		if err != nil {
			return err
		}
	}
	if err = unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	for cap := uintptr(0); cap < 64; cap++ {
		err = unix.Prctl(unix.PR_CAPBSET_DROP, cap, 0, 0, 0)
		if errors.Is(err, unix.EINVAL) {
			break
		}
		if err != nil {
			return err
		}
	}
	if err = unix.Setgroups(nil); err != nil {
		return err
	}
	if err = unix.Setgid(gid); err != nil {
		return err
	}
	if err = unix.Setuid(uid); err != nil {
		return err
	}
	h := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	return unix.Capset(&h, &caps[0])
}
