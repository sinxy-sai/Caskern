package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const logLimit int64 = 8 << 20

type RunOptions struct {
	Name     string   `json:"name"`
	Image    string   `json:"image"`
	Args     []string `json:"args"`
	Env      []string `json:"env"`
	Memory   int      `json:"memory"`
	Pids     int      `json:"pids"`
	Detached bool     `json:"-"`
	Remove   bool     `json:"-"`
}

func (e *Engine) Run(ctx context.Context, o RunOptions) (Container, int, error) {
	if o.Name != "" && !validName.MatchString(o.Name) {
		return Container{}, 1, errors.New("use a 1–63 character name starting with a letter or digit and containing only letters, digits, _, - or .")
	}
	if o.Memory < 0 || (o.Memory > 0 && o.Memory < 8) || o.Memory > 1048576 || o.Pids < 0 || o.Pids > 1048576 {
		return Container{}, 1, errors.New("invalid resource limits, memory must be at least 8 MiB")
	}
	for _, v := range o.Env {
		key, _, ok := strings.Cut(v, "=")
		if !ok || key == "" || strings.ContainsRune(v, 0) {
			return Container{}, 1, errors.New("expected KEY=value")
		}
	}
	im, err := e.Pull(ctx, o.Image)
	if err != nil {
		return Container{}, 1, err
	}
	if o.Name == "" {
		o.Name = "cask-" + newID()[:6]
	}
	args := o.Args
	if len(args) == 0 {
		args = im.Config.Cmd
	}
	command := append(append([]string(nil), im.Config.Entrypoint...), args...)
	if len(command) == 0 || command[0] == "" {
		return Container{}, 1, errors.New("image has no default command, specify a command")
	}
	c := Container{ID: newID(), Name: o.Name, Image: im.Name, ImageID: im.ID, Created: time.Now().UTC(), Status: "created", Command: command, Env: o.Env, Memory: o.Memory, Pids: o.Pids}
	unlock, err := e.lock()
	if err != nil {
		return Container{}, 1, err
	}
	fresh, err := e.image(im.Name)
	if err != nil || fresh.ID != im.ID {
		unlock()
		return Container{}, 1, errors.New("image changed while creating container")
	}
	dir := e.dir(c.Name)
	if err = os.Mkdir(dir, 0700); err != nil {
		unlock()
		if errors.Is(err, os.ErrExist) {
			return Container{}, 1, fmt.Errorf("name %s is already in use", c.Name)
		}
		return Container{}, 1, err
	}
	if err = e.save(&c); err != nil {
		os.RemoveAll(dir)
		unlock()
		return Container{}, 1, err
	}
	return e.launch(c, o.Detached, o.Remove, unlock)
}

func (e *Engine) Start(ref string) (Container, error) {
	unlock, err := e.lock()
	if err != nil {
		return Container{}, err
	}
	c, err := e.lookup(ref)
	if err != nil {
		unlock()
		return Container{}, err
	}
	if c.Status == "running" {
		unlock()
		return Container{}, errors.New("container already running")
	}
	c, _, err = e.launch(c, true, false, unlock)
	return c, err
}

// A small monitor per container owns the child and records its exit status.
// The parent holds the store lock until the monitor has confirmed exec.
func (e *Engine) launch(c Container, detached, remove bool, unlock func()) (Container, int, error) {
	rd, wr, err := os.Pipe()
	if err != nil {
		unlock()
		return c, 1, err
	}
	defer rd.Close()
	cmd := exec.Command("/proc/self/exe", "__monitor", e.home, c.Name, strconv.FormatBool(remove))
	cmd.ExtraFiles = []*os.File{wr}
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if !detached {
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	err = cmd.Start()
	wr.Close()
	if err != nil {
		unlock()
		return c, 1, err
	}
	msg, err := io.ReadAll(io.LimitReader(rd, 64<<10))
	if err == nil && string(msg) != "ok" {
		if len(msg) == 0 {
			msg = []byte("monitor exited before startup")
		}
		err = errors.New(string(msg))
	}
	if err != nil {
		if remove {
			os.RemoveAll(e.dir(c.Name))
		} else {
			c.Status = "exited"
			c.Error = err.Error()
			c.Finished = time.Now().UTC()
			_ = e.save(&c)
		}
		unlock()
		_ = cmd.Wait()
		return c, 1, err
	}
	err = readJSON(filepath.Join(e.dir(c.Name), "config.json"), &c)
	unlock()
	if detached {
		go cmd.Wait()
		return c, 0, err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-signals:
			_ = e.Stop(c.ID, 2*time.Second)
		case <-done:
		}
	}()
	waitErr := cmd.Wait()
	close(done)
	signal.Stop(signals)
	if waitErr != nil && cmd.ProcessState == nil {
		return c, 1, waitErr
	}
	return c, cmd.ProcessState.ExitCode(), err
}

// Start time plus boot ID distinguishes a live process from a recycled PID.
func processKey(pid int) string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" {
		return ""
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(boot)) + ":" + fields[19]
}
func (c Container) alive() bool {
	return c.PID > 1 && c.ProcessKey != "" && c.ProcessKey == processKey(c.PID)
}

func (e *Engine) Stop(ref string, timeout time.Duration) error {
	c, err := e.Inspect(ref)
	if err != nil {
		return err
	}
	if c.Status != "running" {
		return nil
	}
	fd, err := unix.PidfdOpen(c.PID, 0)
	if err != nil {
		if errors.Is(err, unix.ESRCH) {
			return nil
		}
		return err
	}
	defer unix.Close(fd)
	if !c.alive() {
		return nil
	}
	if err = unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		return err
	}
	until := time.Now().Add(timeout)
	for c.alive() && time.Now().Before(until) {
		time.Sleep(40 * time.Millisecond)
	}
	if c.alive() {
		if err = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
			return err
		}
	}
	for range 100 {
		current, err := e.Inspect(c.Name)
		if err != nil || current.ID != c.ID || current.ProcessKey != c.ProcessKey {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("container has not stopped")
}

type output struct {
	file *os.File
	size int64
}

func (w *output) Write(p []byte) (int, error) {
	if w.size+int64(len(p)) > logLimit {
		if err := w.file.Truncate(0); err != nil {
			return 0, err
		}
		w.size = 0
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func Monitor(home, name string, remove bool) int {
	runtime.LockOSThread()
	ack := os.NewFile(3, "ack")
	fail := func(err error) int { fmt.Fprint(ack, err); ack.Close(); return 125 }
	if !validName.MatchString(name) {
		return fail(errors.New("bad name"))
	}
	e := Engine{home: home}
	dir := e.dir(name)
	var c Container
	if err := readJSON(filepath.Join(dir, "config.json"), &c); err != nil {
		return fail(err)
	}
	log, err := os.OpenFile(filepath.Join(dir, "output.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return fail(err)
	}
	defer log.Close()
	info, err := log.Stat()
	if err != nil {
		return fail(err)
	}
	transcript := &output{log, info.Size()}
	rd, wr, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	defer rd.Close()
	defer wr.Close()
	init := exec.Command("/proc/self/exe", "__init", home, name)
	init.ExtraFiles = []*os.File{wr}
	init.Stdin = os.Stdin
	init.Stdout = io.MultiWriter(transcript, os.Stdout)
	init.Stderr = init.Stdout
	init.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: unix.CLONE_NEWUTS | unix.CLONE_NEWIPC | unix.CLONE_NEWPID | unix.CLONE_NEWNS | unix.CLONE_NEWNET,
		Pdeathsig:  syscall.SIGKILL,
	}
	cleanup, err := configureLimits(c, init.SysProcAttr)
	if err != nil {
		return fail(err)
	}
	defer cleanup()
	if err = init.Start(); err != nil {
		return fail(fmt.Errorf("create Linux namespaces: %w", err))
	}
	wr.Close()
	c.PID = init.Process.Pid
	c.ProcessKey = processKey(c.PID)
	_ = rd.SetReadDeadline(time.Now().Add(30 * time.Second))
	msg, err := io.ReadAll(io.LimitReader(rd, 64<<10))
	if err != nil || string(msg) != "exec\n" {
		_ = init.Process.Kill()
		_ = init.Wait()
		if err != nil {
			return fail(err)
		}
		if len(msg) == 0 {
			return fail(errors.New("container init exited before exec, check the resource limits"))
		}
		return fail(errors.New(strings.TrimPrefix(string(msg), "exec\n")))
	}
	c.Started = time.Now().UTC()
	c.Status = "running"
	c.Finished = time.Time{}
	c.ExitCode = nil
	c.Error = ""
	if err = e.save(&c); err != nil {
		_ = init.Process.Kill()
		_ = init.Wait()
		return fail(err)
	}
	fmt.Fprint(ack, "ok")
	ack.Close()
	_ = init.Wait()
	code := init.ProcessState.ExitCode()
	if st, ok := init.ProcessState.Sys().(syscall.WaitStatus); ok && st.Signaled() {
		code = 128 + int(st.Signal())
	}
	c.Status = "exited"
	c.ExitCode = &code
	c.PID = 0
	c.Finished = time.Now().UTC()
	unlock, err := e.lock()
	if err != nil {
		return 125
	}
	defer unlock()
	var latest Container
	if readJSON(filepath.Join(dir, "config.json"), &latest) == nil && latest.ID == c.ID && latest.Started.Equal(c.Started) {
		c.ProcessKey = ""
		if remove {
			_ = os.RemoveAll(dir)
		} else {
			_ = e.save(&c)
		}
	}
	return code
}

func configureLimits(c Container, attr *syscall.SysProcAttr) (func(), error) {
	if c.Memory == 0 && c.Pids == 0 {
		return func() {}, nil
	}
	path := filepath.Join("/sys/fs/cgroup", "caskern-"+c.ID+"-"+newID())
	if err := os.Mkdir(path, 0755); err != nil {
		return nil, fmt.Errorf("cgroup v2: %w", err)
	}
	for key, n := range map[string]int64{"memory.max": int64(c.Memory) << 20, "pids.max": int64(c.Pids)} {
		if n == 0 {
			continue
		}
		if err := os.WriteFile(filepath.Join(path, key), []byte(strconv.FormatInt(n, 10)), 0644); err != nil {
			os.Remove(path)
			return nil, fmt.Errorf("cgroup v2 %s controller unavailable: %w", key, err)
		}
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		os.Remove(path)
		return nil, err
	}
	attr.UseCgroupFD = true
	attr.CgroupFD = fd
	attr.Cloneflags |= unix.CLONE_NEWCGROUP
	return func() { unix.Close(fd); os.Remove(path) }, nil
}
