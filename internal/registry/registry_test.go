package registry

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	for ref, want := range map[string]string{
		"busybox": "busybox:latest", "docker.io/library/alpine:3.21": "alpine:3.21", "ghcr.io/org/example:RC-2": "ghcr.io/org/example:RC-2",
		"caskern/hello": Demo,
	} {
		got, err := Normalize(ref)
		if err != nil || got != want {
			t.Errorf("%s returned %q %v", ref, got, err)
		}
	}
	for _, ref := range []string{"", "../folder", "/bad", "a/b:", "a;echo", "Test", "ghcr.io/../bad", "127.0.0.1:5000/foo", "bad.net/test", "test:tag@sha256:abc", "docker.io/", "a?b"} {
		if _, err := Normalize(ref); err == nil {
			t.Errorf("accepted %q", ref)
		}
	}
}

func TestRegistry(t *testing.T) {
	digest := func(s string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(s))) }
	for _, alter := range []string{"", "layer", "manifest", "config", "platform"} {
		t.Run("alter_"+alter, func(t *testing.T) {
			config := fmt.Sprintf(`{"os":"linux","architecture":%q,"config":{"Cmd":["/bin/true"],"Env":["HI=1"]}}`, runtime.GOARCH)
			data := "verified payload"
			manifest := fmt.Sprintf(`{"schemaVersion":2,"config":{"digest":%q},"layers":[{"digest":%q}]}`, digest(config), digest(data))
			platform := runtime.GOARCH
			if alter == "platform" {
				platform = "unsupported"
			}
			index := fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"platform":{"os":"linux","architecture":%q},"digest":%q}]}`, platform, digest(manifest))
			objects := map[string]string{"manifests/latest": index, "manifests/" + digest(manifest): manifest, "blobs/" + digest(config): config, "blobs/" + digest(data): data}
			key := map[string]string{"layer": "blobs/" + digest(data), "manifest": "manifests/" + digest(manifest), "config": "blobs/" + digest(config)}[alter]
			if key != "" {
				objects[key] += "!"
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/auth" && r.URL.Query().Get("scope") == "repository:library/example:pull" {
					fmt.Fprint(w, `{"token":"ok"}`)
					return
				}
				if r.Header.Get("Authorization") != "Bearer ok" {
					http.Error(w, "bad auth", 401)
					return
				}
				val, ok := objects[strings.TrimPrefix(r.URL.Path, "/v2/library/example/")]
				if !ok {
					http.NotFound(w, r)
					return
				}
				fmt.Fprint(w, val)
			}))
			defer srv.Close()
			c := newClient("example")
			c.base = srv.URL
			c.auth = srv.URL + "/auth"
			ctx := context.Background()
			if err := c.authenticate(ctx); err != nil {
				t.Fatal(err)
			}
			applied := false
			got, id, err := c.download(ctx, "latest", t.TempDir(), func(path string) error {
				applied = true
				raw, err := os.ReadFile(path)
				if string(raw) != data {
					t.Fatal("incorrect layer contents")
				}
				return err
			})
			if alter == "" {
				if err != nil || !applied || id != digest(manifest) || got.Cmd[0] != "/bin/true" {
					t.Fatalf("%+v, %s, %v", got, id, err)
				}
			} else if err == nil || applied {
				t.Fatal("corrupt or incompatible image accepted")
			}
		})
	}
}
