package engine

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

type budget struct {
	bytes   int64
	entries int
}

func scanLayer(file string, visit func(*tar.Header, io.Reader) error) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	b := bufio.NewReader(f)
	magic, _ := b.Peek(2)
	var r io.Reader = b
	if string(magic) == "\x1f\x8b" {
		gz, err := gzip.NewReader(b)
		if err != nil {
			return err
		}
		defer gz.Close()
		r = gz
	}
	limited := &io.LimitedReader{R: r, N: 3 << 30}
	tr := tar.NewReader(limited)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if err = visit(h, tr); err != nil {
			return fmt.Errorf("entry %q: %w", h.Name, err)
		}
	}
	if _, err = io.Copy(io.Discard, limited); err != nil {
		return err
	}
	if limited.N == 0 {
		return errors.New("uncompressed layer exceeds 3 GiB")
	}
	return nil
}

func cleanName(name string) (string, error) {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains("/"+name+"/", "/../") {
		return "", errors.New("unsafe archive path")
	}
	return path.Clean(name), nil
}

// Whiteouts operate on lower layers only. Apply them before extracting any
// entries, even when the tar writer placed a marker after its replacements.
func (b *budget) apply(dir, file string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	err = scanLayer(file, func(h *tar.Header, _ io.Reader) error {
		b.entries++
		if h.Size < 0 || h.Size > (2<<30)-b.bytes || b.entries > 200000 {
			return errors.New("image exceeds 2 GiB or 200000 entries")
		}
		b.bytes += h.Size
		name, err := cleanName(h.Name)
		if err != nil {
			return err
		}
		base, parent := path.Base(name), path.Dir(name)
		if !strings.HasPrefix(base, ".wh.") {
			return nil
		}
		if base == ".wh..wh..opq" {
			d, err := root.Open(parent)
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			defer d.Close()
			files, err := d.Readdirnames(-1)
			if err != nil {
				return err
			}
			for _, sub := range files {
				if err = root.RemoveAll(path.Join(parent, sub)); err != nil {
					return err
				}
			}
			return nil
		}
		target := strings.TrimPrefix(base, ".wh.")
		if target == "" || target == "." || target == ".." {
			return errors.New("invalid whiteout")
		}
		return root.RemoveAll(path.Join(parent, target))
	})
	if err != nil {
		return err
	}

	return scanLayer(file, func(h *tar.Header, r io.Reader) error {
		name, err := cleanName(h.Name)
		if err != nil {
			return err
		}
		if name == "." || strings.HasPrefix(path.Base(name), ".wh.") {
			return nil
		}
		if err = root.MkdirAll(path.Dir(name), 0755); err != nil {
			return err
		}
		prev, err := root.Lstat(name)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if prev != nil && !(h.Typeflag == tar.TypeDir && prev.IsDir()) {
			if err = root.RemoveAll(name); err != nil {
				return err
			}
		}
		mode := os.FileMode(h.Mode) & 0777
		if h.Mode&01000 != 0 {
			mode |= os.ModeSticky
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err = root.MkdirAll(name, 0755); err != nil {
				return err
			}
			if err = root.Chmod(name, mode); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, r)
			if err == nil {
				err = f.Chmod(mode)
			}
			closeErr := f.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
		case tar.TypeSymlink:
			// Absolute targets are valid inside a container. os.Root blocks any
			// later extraction that tries to traverse such a link on the host.
			if err = root.Symlink(h.Linkname, name); err != nil {
				return err
			}
		case tar.TypeLink:
			target, err := cleanName(h.Linkname)
			if err != nil {
				return err
			}
			info, err := root.Lstat(target)
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return errors.New("expected regular hard link target")
			}
			return root.Link(target, name)
		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			// /dev gets a private tmpfs with a small set of devices at startup.
			return nil
		default:
			return fmt.Errorf("unsupported tar entry type %d", h.Typeflag)
		}
		if h.Uid < 0 || h.Gid < 0 || int64(h.Uid) > 1<<31-1 || int64(h.Gid) > 1<<31-1 {
			return errors.New("invalid file owner")
		}
		return root.Lchown(name, h.Uid, h.Gid)
	})
}
