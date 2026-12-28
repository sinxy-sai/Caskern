// The Windows launcher uses the user's WSL2 distribution. No Docker daemon
// or network installer is needed; the engine is bundled with the executable.
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

//go:embed payload
var payload embed.FS

var version = "dev"

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"ui", "--port", "0"}
	}
	if args[0] == "version" || args[0] == "--version" || args[0] == "-v" {
		fmt.Printf("Caskern %s windows/%s (WSL2)\n", version, runtime.GOARCH)
		return
	}
	code, err := launch(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "caskern:", err)
		if len(os.Args) == 1 {
			fmt.Fprintln(os.Stderr, "Press Enter to close.")
			_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		}
		os.Exit(1)
	}
	os.Exit(code)
}

func wsl(args ...string) *exec.Cmd {
	base := []string{}
	if distro := os.Getenv("CASKERN_DISTRO"); distro != "" {
		base = append(base, "--distribution", distro)
	}
	base = append(base, "--user", "root", "--exec")
	cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "wsl.exe"), append(base, args...)...)
	cmd.Stderr = os.Stderr
	return cmd
}

// Use a content-addressed executable so concurrent invocations and upgrades
// cannot replace the executable of another version while it is launching.
func prepare() (string, error) {
	data, err := payload.ReadFile("payload/linux.gz")
	if err != nil {
		return "", errors.New("Linux engine missing; build with go run ./scripts/release.go")
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	defer gz.Close()
	sum := sha256.New()
	if _, err = io.Copy(sum, gz); err != nil {
		return "", err
	}
	digest := fmt.Sprintf("%x", sum.Sum(nil))
	const dir = "/var/lib/caskern/bin"
	binary := dir + "/" + digest
	const stage = `set -eu
umask 077
dir=/var/lib/caskern/bin
[ "$(uname -m)" = x86_64 ] || { echo "WSL2 x86_64 required" >&2; exit 1; }
mkdir -p "$dir"
cd "$dir"
if test -f "$1" && printf '%s  %s\n' "$1" "$1" | sha256sum -c --status; then
  cat >/dev/null
  exit 0
fi
tmp=$(mktemp .engine.XXXXXXXX)
trap 'rm -f -- "$tmp"' EXIT
gzip -dc >"$tmp"
printf '%s  %s\n' "$1" "$tmp" | sha256sum -c --status
chmod 700 "$tmp"
mv -f -- "$tmp" "$1"`
	cmd := wsl("/bin/sh", "-c", stage, "caskern", digest)
	cmd.Stdin = bytes.NewReader(data)
	if err = cmd.Run(); err != nil {
		return "", fmt.Errorf("cannot prepare Linux engine: %w. Check WSL2 and CASKERN_DISTRO (e.g. Ubuntu)", err)
	}
	return binary, nil
}

func launch(args []string) (int, error) {
	binary, err := prepare()
	if err != nil {
		return 1, err
	}
	input := os.Stdin
	if args[0] == "import" && len(args) == 3 && args[1] != "-" {
		input, err = os.Open(args[1])
		if err != nil {
			return 1, err
		}
		defer input.Close()
		args[1] = "-"
	}
	cmd := wsl(append([]string{binary}, args...)...)
	cmd.Stdin = input
	if args[0] == "ui" && os.Getenv("CASKERN_NO_BROWSER") != "1" {
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return 1, err
		}
		if err = cmd.Start(); err != nil {
			return 1, err
		}
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			fmt.Println(line)
			if strings.HasPrefix(line, "http://127.0.0.1:") {
				go openPage(line)
			}
		}
		err = cmd.Wait()
		if err != nil {
			return 1, err
		}
		return 0, nil
	}
	cmd.Stdout = os.Stdout
	err = cmd.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), nil
	}
	return 0, err
}

func openPage(addr string) {
	u, err := url.Parse(addr)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Scheme != "http" || u.Port() == "" {
		return
	}
	for range 25 {
		conn, err := net.DialTimeout("tcp", u.Host, 250*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		time.Sleep(120 * time.Millisecond)
	}
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "rundll32.exe")
	if err = exec.Command(exe, "url.dll,FileProtocolHandler", addr).Run(); err != nil {
		fmt.Fprintln(os.Stderr, "Open the URL above in a local browser.")
	}
}
