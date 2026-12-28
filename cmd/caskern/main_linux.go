package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/sinxy-sai/Caskern/internal/dashboard"
	"github.com/sinxy-sai/Caskern/internal/engine"
)

var version = "dev"

const help = `Caskern · small Linux containers in Go
Usage: caskern COMMAND [OPTIONS]

  ui [--port 7331]                      Local web dashboard
  pull IMAGE                            Cache a Docker Hub or ghcr.io image
  import FILE|- IMAGE                   Import a tar or tar.gz root filesystem
  images                                List local images
  rmi IMAGE                             Remove an unused image
  run [-d] [--rm] [--name NAME] [-e KEY=VALUE] [--memory MiB] [--pids-limit N]
      IMAGE [COMMAND [ARG...]]          Create and run a container
  ps [-a]                               List running or all containers
  inspect NAME|ID                       Print the container's JSON record
  logs NAME|ID                          Read combined stdout and stderr
  stop [-t SECONDS] NAME|ID             Send TERM, then KILL after timeout
  start NAME|ID                         Restart with the same writable layer
  rm NAME|ID                            Remove a stopped container and its data
  version                               Print version and platform

Offline example: caskern run --rm caskern/hello
Only run trusted images. Container networking is isolated.
`

func main() {
	if os.Args[0] == "/hello" {
		demo()
		return
	}
	args := os.Args[1:]
	if len(args) == 4 && args[0] == "__monitor" {
		os.Exit(engine.Monitor(args[1], args[2], args[3] == "true"))
	}
	if len(args) == 3 && args[0] == "__init" {
		os.Exit(engine.Init(args[1], args[2]))
	}
	code, err := cli(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "caskern:", err)
		os.Exit(1)
	}
	os.Exit(code)
}

func demo() {
	host, _ := os.Hostname()
	fmt.Printf("Hello from Caskern!\nHost: %s  PID: %d  Platform: linux/%s\n", host, os.Getpid(), runtime.GOARCH)
	if len(os.Args) < 2 || os.Args[1] != "--watch" {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Println("Container is running. Waiting for a stop signal.")
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			fmt.Println("Stopped.")
			return
		case now := <-t.C:
			fmt.Println(now.UTC().Format(time.RFC3339), "·", host, "is alive")
		}
	}
}

func cli(args []string) (int, error) {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Print(help)
		return 0, nil
	}
	command, args := args[0], args[1:]
	switch command {
	case "version", "--version", "-v":
		fmt.Printf("Caskern %s linux/%s\n", version, runtime.GOARCH)
		return 0, nil
	case "ps", "stop", "run", "ui":
	case "images", "import", "inspect", "logs", "rm", "start", "rmi", "pull":
		count := 1
		if command == "images" {
			count = 0
		} else if command == "import" {
			count = 2
		}
		if len(args) != count {
			return 1, fmt.Errorf("%s takes %d argument(s), see caskern help", command, count)
		}
	default:
		return 1, fmt.Errorf("unknown command %q, see caskern help", command)
	}
	home := os.Getenv("CASKERN_HOME")
	if home == "" {
		home = "/var/lib/caskern"
	}
	e, err := engine.Open(home)
	if err != nil {
		return 1, err
	}
	ctx := context.Background()
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	out := tabwriter.NewWriter(os.Stdout, 0, 4, 3, ' ', 0)
	switch command {
	case "ui":
		port := fs.Int("port", 7331, "loopback port (0 for automatic)")
		if err = fs.Parse(args); err != nil {
			return 1, err
		}
		if fs.NArg() != 0 || *port < 0 || *port > 65535 {
			return 1, errors.New("usage: caskern ui [--port 7331]")
		}
		return 0, dashboard.Serve(e, version, *port)
	case "pull", "import":
		var im engine.Image
		if command == "pull" {
			im, err = e.Pull(ctx, args[0])
		} else {
			f := os.Stdin
			if args[0] != "-" {
				f, err = os.Open(args[0])
				if err != nil {
					return 1, err
				}
				defer f.Close()
			}
			im, err = e.Import(ctx, args[1], f)
		}
		if err == nil {
			fmt.Println(im.Name, im.Digest)
		}
	case "images", "ps":
		all := false
		if command == "ps" {
			fs.BoolVar(&all, "a", false, "show stopped containers too")
			if err = fs.Parse(args); err != nil {
				return 1, err
			}
			if fs.NArg() != 0 {
				return 1, errors.New("usage: caskern ps [-a]")
			}
		}
		s, err := e.Snapshot()
		if err != nil {
			return 1, err
		}
		if command == "images" {
			fmt.Fprintln(out, "IMAGE\tIMAGE ID\tSIZE\tCREATED (UTC)")
			for _, im := range s.Images {
				fmt.Fprintf(out, "%s\t%s\t%.1f MiB\t%s\n", im.Name, im.ID, float64(im.Size)/(1<<20), im.Created.Format(time.DateTime))
			}
		} else {
			fmt.Fprintln(out, "CONTAINER ID\tNAME\tIMAGE\tSTATUS\tCOMMAND")
			for _, c := range s.Containers {
				if !all && c.Status != "running" {
					continue
				}
				status := c.Status
				if c.ExitCode != nil {
					status += " (" + strconv.Itoa(*c.ExitCode) + ")"
				}
				fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%q\n", c.ID, c.Name, c.Image, status, strings.Join(c.Command, " "))
			}
		}
		err = out.Flush()
	case "run":
		var o engine.RunOptions
		fs.StringVar(&o.Name, "name", "", "container name")
		fs.BoolVar(&o.Detached, "d", false, "run in background")
		fs.BoolVar(&o.Remove, "rm", false, "delete on exit")
		fs.IntVar(&o.Memory, "memory", 0, "memory limit in MiB (cgroup v2)")
		fs.IntVar(&o.Pids, "pids-limit", 0, "maximum number of tasks (cgroup v2)")
		fs.Func("e", "KEY=value (repeatable)", func(v string) error { o.Env = append(o.Env, v); return nil })
		if err = fs.Parse(args); err != nil {
			return 1, err
		}
		if fs.NArg() < 1 {
			return 1, errors.New("usage: caskern run [OPTIONS] IMAGE [COMMAND...]")
		}
		o.Image = fs.Arg(0)
		o.Args = fs.Args()[1:]
		c, code, err := e.Run(ctx, o)
		if err == nil && o.Detached {
			fmt.Println(c.ID)
		}
		return code, err
	case "logs":
		data, err := e.Logs(args[0], 0)
		if err != nil {
			return 1, err
		}
		_, err = os.Stdout.Write(data)
		return 0, err
	case "inspect":
		c, err := e.Inspect(args[0])
		if err != nil {
			return 1, err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(c)
	case "stop":
		timeout := fs.Int("t", 3, "seconds before SIGKILL")
		if err = fs.Parse(args); err != nil {
			return 1, err
		}
		if fs.NArg() != 1 || *timeout < 0 || *timeout > 3600 {
			return 1, errors.New("usage: caskern stop [-t SECONDS] NAME")
		}
		args = fs.Args()
		err = e.Stop(args[0], time.Duration(*timeout)*time.Second)
	case "start":
		_, err = e.Start(args[0])
	case "rm":
		err = e.Remove(args[0])
	case "rmi":
		err = e.RemoveImage(args[0])
	}
	if err == nil && (command == "stop" || command == "start" || command == "rm" || command == "rmi") {
		_, err = io.WriteString(os.Stdout, args[0]+"\n")
	}
	return 0, err
}
