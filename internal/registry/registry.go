// Package registry downloads public OCI and Docker schema 2 images.
package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	Demo          = "caskern/hello:latest"
	manifestTypes = "application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json"
	maxJSON       = 8 << 20
	maxLayer      = 1 << 30
)

var (
	refPattern    = regexp.MustCompile(`^([a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*)(?::([a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}))?$`)
	digestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

func Normalize(ref string) (string, error) {
	ref = strings.TrimPrefix(ref, "docker.io/")
	if len(ref) > 255 || !refPattern.MatchString(ref) {
		return "", fmt.Errorf("invalid image name %q (expected repository[:tag])", ref)
	}
	if head, _, ok := strings.Cut(ref, "/"); ok && strings.Contains(head, ".") && head != "ghcr.io" {
		return "", errors.New("supported registries: docker.io and ghcr.io")
	}
	if !strings.Contains(ref, ":") {
		ref += ":latest"
	}
	if strings.HasPrefix(ref, "library/") && strings.Count(ref, "/") == 1 {
		ref = strings.TrimPrefix(ref, "library/")
	}
	return ref, nil
}

type Config struct {
	Env        []string
	Entrypoint []string
	Cmd        []string
	WorkingDir string
	User       string
}

type descriptor struct {
	MediaType string
	Digest    string
	Size      int64
	Platform  struct{ OS, Architecture string }
}
type manifest struct {
	SchemaVersion int
	Manifests     []descriptor
	Config        descriptor
	Layers        []descriptor
}

type client struct {
	base, auth, service, repo, token string
	http                             *http.Client
}

func newClient(repo string) *client {
	c := &client{base: "https://registry-1.docker.io", auth: "https://auth.docker.io/token", service: "registry.docker.io", repo: repo,
		http: &http.Client{Timeout: 3 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || len(via) >= 6 {
				return errors.New("invalid registry redirect")
			}
			if req.URL.Host != via[0].URL.Host {
				req.Header.Del("Authorization")
			}
			return nil
		}}}
	if strings.HasPrefix(repo, "ghcr.io/") {
		c.base, c.auth, c.service, c.repo = "https://ghcr.io", "https://ghcr.io/token", "ghcr.io", strings.TrimPrefix(repo, "ghcr.io/")
	} else if !strings.Contains(repo, "/") {
		c.repo = "library/" + repo
	}
	return c
}

func (c *client) get(ctx context.Context, addr string, auth bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", addr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Caskern")
	if auth {
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Accept", manifestTypes)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("%s: %s", req.URL.Host, res.Status)
	}
	return res, nil
}

func (c *client) authenticate(ctx context.Context) error {
	q := url.Values{"scope": {"repository:" + c.repo + ":pull"}, "service": {c.service}}
	res, err := c.get(ctx, c.auth+"?"+q.Encode(), false)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var reply struct {
		Token  string
		Access string `json:"access_token"`
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&reply); err != nil {
		return err
	}
	c.token = reply.Token
	if c.token == "" {
		c.token = reply.Access
	}
	if c.token == "" {
		return errors.New("no anonymous access token")
	}
	return nil
}

func (c *client) fetch(ctx context.Context, kind, id string, limit int64, dst io.Writer) (string, error) {
	if kind == "blobs" || strings.Contains(id, ":") {
		if !digestPattern.MatchString(id) {
			return "", errors.New("invalid sha256 descriptor")
		}
	}
	res, err := c.get(ctx, c.base+"/v2/"+c.repo+"/"+kind+"/"+id, true)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(sum, dst), io.LimitReader(res.Body, limit+1))
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", fmt.Errorf("registry object exceeds %d bytes", limit)
	}
	digest := "sha256:" + hex.EncodeToString(sum.Sum(nil))
	expected := id
	if !strings.Contains(id, ":") {
		expected = res.Header.Get("Docker-Content-Digest")
	}
	if expected != "" && expected != digest {
		return "", fmt.Errorf("digest mismatch for %s", id)
	}
	return digest, nil
}

func (c *client) resolve(ctx context.Context, tag string) (manifest, string, error) {
	var m manifest
	for depth := 0; depth <= 2; depth++ {
		var data strings.Builder
		digest, err := c.fetch(ctx, "manifests", tag, maxJSON, &data)
		if err != nil {
			return m, "", err
		}
		m = manifest{}
		if err = json.Unmarshal([]byte(data.String()), &m); err != nil {
			return m, "", err
		}
		if m.SchemaVersion != 2 {
			return m, "", errors.New("expected OCI or Docker schema 2 manifest")
		}
		if len(m.Manifests) == 0 {
			return m, digest, nil
		}
		tag = ""
		for _, d := range m.Manifests {
			if d.Platform.OS == "linux" && d.Platform.Architecture == runtime.GOARCH && digestPattern.MatchString(d.Digest) {
				tag = d.Digest
				break
			}
		}
		if tag == "" {
			return m, "", fmt.Errorf("no linux/%s manifest found", runtime.GOARCH)
		}
	}
	return m, "", errors.New("too many nested image indexes")
}

// Pull verifies each object before the engine sees its contents. Only one
// compressed layer needs to exist on disk at a time.
func Pull(ctx context.Context, ref, dir string, apply func(path string) error) (Config, string, error) {
	repo, tag, _ := strings.Cut(ref, ":")
	c := newClient(repo)
	if err := c.authenticate(ctx); err != nil {
		return Config{}, "", err
	}
	return c.download(ctx, tag, dir, apply)
}

func (c *client) download(ctx context.Context, tag, dir string, apply func(string) error) (Config, string, error) {
	m, digest, err := c.resolve(ctx, tag)
	if err != nil {
		return Config{}, "", err
	}
	var doc struct {
		OS, Architecture string
		Config           Config
	}
	var data strings.Builder
	if _, err = c.fetch(ctx, "blobs", m.Config.Digest, maxJSON, &data); err != nil {
		return Config{}, "", err
	}
	if err = json.Unmarshal([]byte(data.String()), &doc); err != nil {
		return Config{}, "", err
	}
	if doc.OS != "linux" || doc.Architecture != runtime.GOARCH {
		return Config{}, "", fmt.Errorf("unsupported platform %s/%s", doc.OS, doc.Architecture)
	}
	if len(m.Layers) > 128 {
		return Config{}, "", errors.New("image has more than 128 layers")
	}
	for i, layer := range m.Layers {
		if strings.Contains(layer.MediaType, "zstd") {
			return Config{}, "", errors.New("zstd layers are not supported")
		}
		if layer.Size > maxLayer {
			return Config{}, "", errors.New("layer exceeds 1 GiB")
		}
		path := filepath.Join(dir, "layer.tar")
		f, err := os.Create(path)
		if err != nil {
			return Config{}, "", err
		}
		_, err = c.fetch(ctx, "blobs", layer.Digest, maxLayer, f)
		closeErr := f.Close()
		if err != nil {
			return Config{}, "", err
		}
		if closeErr != nil {
			return Config{}, "", closeErr
		}
		if err = apply(path); err != nil {
			return Config{}, "", fmt.Errorf("layer %d: %w", i+1, err)
		}
		if err = os.Remove(path); err != nil {
			return Config{}, "", err
		}
	}
	return doc.Config, digest, nil
}
