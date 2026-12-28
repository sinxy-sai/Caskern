// Run from the repository root with Go >= 1.25 and MinGW windres.
package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var version string
var checksums strings.Builder

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func run(target, arch, program string, args ...string) {
	cmd := exec.Command(program, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+target, "GOARCH="+arch)
	check(cmd.Run())
}

func build(target, arch, out string) {
	fmt.Println("Building", target, arch)
	run(target, arch, "go", "build", "-trimpath", "-buildvcs=false", "-ldflags", "-s -w -X main.version="+version, "-o", "dist/"+out, "./cmd/caskern")
}

func contents(path string) []byte {
	b, err := os.ReadFile(path)
	check(err)
	return b
}

func gzipFile(path string, data []byte) {
	f, err := os.Create(path)
	check(err)
	z := gzip.NewWriter(f)
	_, err = z.Write(data)
	check(err)
	check(z.Close())
	check(f.Close())
}

func bundle(target, arch, bin string) {
	windows := target == "windows"
	name := "caskern-" + version + "-" + target + "-" + arch
	if windows {
		name += ".zip"
	} else {
		name += ".tar.gz"
	}
	path := filepath.Join("dist", name)
	f, err := os.Create(path)
	check(err)
	var tw *tar.Writer
	var gz *gzip.Writer
	var zw *zip.Writer
	if windows {
		zw = zip.NewWriter(f)
	} else {
		gz = gzip.NewWriter(f)
		tw = tar.NewWriter(gz)
	}
	add := func(dest, src string, mode int64) {
		data := contents(src)
		var w io.Writer
		var err error
		if windows {
			w, err = zw.Create(dest)
		} else {
			err = tw.WriteHeader(&tar.Header{Name: dest, Mode: mode, Size: int64(len(data)), Typeflag: tar.TypeReg})
			w = tw
		}
		check(err)
		_, err = w.Write(data)
		check(err)
	}
	if windows {
		add("caskern.exe", "dist/"+bin, 0755)
	} else {
		add("caskern", "dist/"+bin, 0755)
		add("caskern.png", "assets/caskern.png", 0644)
	}
	for _, doc := range []string{"README.md", "LICENSE", "THIRD_PARTY_NOTICES.txt", "assets/dashboard.png", "assets/mark-dark.svg", "internal/dashboard/static/mark.svg"} {
		add(doc, doc, 0644)
	}
	if windows {
		check(zw.Close())
	} else {
		check(tw.Close())
		check(gz.Close())
	}
	check(f.Close())
	fmt.Fprintf(&checksums, "%x  %s\n", sha256.Sum256(contents(path)), name)
}

func main() {
	version = "dev"
	if len(os.Args) > 1 {
		version = os.Args[1]
	}
	if !regexp.MustCompile(`^(dev|v[0-9]+\.[0-9]+\.[0-9]+)$`).MatchString(version) {
		log.Fatal("expected dev or vMAJOR.MINOR.PATCH")
	}
	check(os.MkdirAll("dist", 0755))
	build("linux", "amd64", "caskern")
	build("linux", "arm64", "caskern-arm64")
	gzipFile("cmd/caskern/payload/linux.gz", contents("dist/caskern"))
	windres := "windres"
	if os.Getenv("WINDRES") != "" {
		windres = os.Getenv("WINDRES")
	}
	run("windows", "amd64", windres, "-I", "assets", "-i", "assets/caskern.rc", "-O", "coff", "-o", "cmd/caskern/resource_windows_amd64.syso")
	build("windows", "amd64", "caskern.exe")
	bundle("linux", "amd64", "caskern")
	bundle("linux", "arm64", "caskern-arm64")
	bundle("windows", "amd64", "caskern.exe")
	check(os.WriteFile("dist/SHA256SUMS", []byte(checksums.String()), 0644))
	fmt.Print(checksums.String())
}
