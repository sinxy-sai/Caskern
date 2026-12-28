package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type entry struct {
	name, data string
	kind       byte
}

func layer(t *testing.T, entries ...entry) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)
	for _, item := range entries {
		h := tar.Header{Name: item.name, Typeflag: item.kind, Mode: 0755, Uid: os.Getuid(), Gid: os.Getgid()}
		if item.kind == tar.TypeReg {
			h.Size = int64(len(item.data))
		} else {
			h.Linkname = item.data
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if item.kind == tar.TypeReg {
			if _, err := io.WriteString(w, item.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "img.tgz")
	if err := os.WriteFile(file, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}
func TestLayers(t *testing.T) {
	dir := t.TempDir()
	var b budget
	lower := layer(t, entry{"a/old", "old", tar.TypeReg}, entry{"file", "x", tar.TypeReg}, entry{"b", "b", tar.TypeReg})
	upper := layer(t, entry{"a/new", "new", tar.TypeReg}, entry{"a/.wh..wh..opq", "", tar.TypeReg}, entry{".wh.file", "", tar.TypeReg}, entry{"copy", "a/new", tar.TypeLink}, entry{"relative", "copy", tar.TypeSymlink})
	for _, l := range []string{lower, upper} {
		if err := b.apply(dir, l); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"file", "a/old", "a/.wh..wh..opq", ".wh.file"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("unexpected file %q", name)
		}
	}
	for name, val := range map[string]string{"b": "b", "a/new": "new", "copy": "new", "relative": "new"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != val {
			t.Errorf("%s = %s, %v", name, data, err)
		}
	}
}
func TestRejectEscapes(t *testing.T) {
	parent := t.TempDir()
	for _, entries := range [][]entry{
		{{"../outside", "x", tar.TypeReg}},
		{{filepath.Join(parent, "outside"), "x", tar.TypeReg}},
		{{"link", "..", tar.TypeSymlink}, {"link/outside", "x", tar.TypeReg}},
		{{"link", parent, tar.TypeSymlink}, {"link/outside", "x", tar.TypeReg}},
		{{"copy", "../outside", tar.TypeLink}},
		{{".wh...", "", tar.TypeReg}},
	} {
		dir, err := os.MkdirTemp(parent, "root-")
		if err != nil {
			t.Fatal(err)
		}
		var b budget
		if err = b.apply(dir, layer(t, entries...)); err == nil {
			t.Errorf("accepted %v", entries)
		}
		if _, err = os.Stat(filepath.Join(parent, "outside")); !os.IsNotExist(err) {
			t.Fatal("wrote outside root")
		}
	}
}
func TestStoreAndOwnership(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	e, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := e.Snapshot()
	if err != nil || len(s.Images) != 1 || len(s.Containers) != 0 {
		t.Fatalf("initial store: %+v %v", s, err)
	}
	for _, name := range []string{".", "..", "foo/bar", "-option", "../file", "!"} {
		if _, _, err = e.Run(t.Context(), RunOptions{Name: name, Image: "caskern/hello"}); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	if _, err = e.Import(t.Context(), "bad", bytes.NewBufferString("not tar")); err == nil {
		t.Fatal("accepted bad archive")
	}
	s, _ = e.Snapshot()
	if len(s.Images) != 1 {
		t.Fatal("incomplete image visible")
	}
	if err = e.RemoveImage("caskern/hello"); err != nil {
		t.Fatal(err)
	}
	if _, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	s, _ = e.Snapshot()
	if len(s.Images) != 0 {
		t.Fatal("removed image reappeared")
	}
}
