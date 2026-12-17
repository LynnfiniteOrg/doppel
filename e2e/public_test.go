package e2e

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

const (
	pocketbaseVersion = "0.40.6"
	realworldRepo     = "https://github.com/gothinkster/node-express-realworld-example-app.git"
	realworldCommit   = "30b68e1e881462b2f4164ea09ab4c4f5699c7b0b"
)

func requirePublic(t *testing.T) {
	if os.Getenv("DOPPEL_PUBLIC_APPS") == "" {
		t.Skip("set DOPPEL_PUBLIC_APPS=1 to download and test the public apps")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the public app tests run on macOS and Linux")
	}
}

func publicCache(t *testing.T) string {
	dir := os.Getenv("DOPPEL_PUBLIC_CACHE")
	if dir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		dir = filepath.Join(base, "doppel-e2e")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func sh(t *testing.T, dir string, env []string, argv ...string) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
}

func pocketbaseBinary(t *testing.T) string {
	dir := filepath.Join(publicCache(t), "pocketbase-linux-"+pocketbaseVersion)
	bin := filepath.Join(dir, "pocketbase")
	if _, err := os.Stat(bin); err == nil {
		return bin
	}
	url := fmt.Sprintf("https://github.com/pocketbase/pocketbase/releases/download/v%[1]s/pocketbase_%[1]s_%[2]s_%[3]s.zip", pocketbaseVersion, "linux", runtime.GOARCH)
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("download %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if f.Name != "pocketbase" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		tmp := bin + ".download"
		out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(out, rc); err != nil {
			t.Fatal(err)
		}
		out.Close()
		if err := os.Rename(tmp, bin); err != nil {
			t.Fatal(err)
		}
		return bin
	}
	t.Fatalf("no pocketbase binary in %s", url)
	return ""
}

func pocketbaseCode(t *testing.T, hooks string) string {
	bin := pocketbaseBinary(t)
	dir := filepath.Join(t.TempDir(), "pocketbase")
	if err := copyTree(filepath.Join(repoRoot, "examples", "public", "pocketbase"), dir); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"pb_hooks", "pb_migrations"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pocketbase"), data, 0755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "doppel.json")
	data, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["runtime"] = map[string]any{"image": requireContainer(t)}
	data, err = json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0644); err != nil {
		t.Fatal(err)
	}
	if hooks != "" {
		if err := os.WriteFile(filepath.Join(dir, "pb_hooks", "main.pb.js"), []byte(hooks), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func realworldCheckout(t *testing.T) string {
	dir := filepath.Join(publicCache(t), "realworld-"+realworldCommit[:12])
	stamp := filepath.Join(dir, ".doppel-ready")
	if _, err := os.Stat(stamp); err == nil {
		return dir
	}
	os.RemoveAll(dir)
	sh(t, publicCache(t), nil, "git", "clone", "--quiet", realworldRepo, dir)
	sh(t, dir, nil, "git", "checkout", "--quiet", realworldCommit)
	env := []string{"CHECKPOINT_DISABLE=1", "NX_DAEMON=false"}
	sh(t, dir, env, "npm", "ci", "--no-audit", "--no-fund")
	sh(t, dir, env, "npx", "--no-install", "prisma", "generate")
	sh(t, dir, env, "npx", "--no-install", "nx", "build", "api")
	if err := os.WriteFile(stamp, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func realworldCode(t *testing.T, edit func(dir string)) string {
	src := realworldCheckout(t)
	dir := filepath.Join(t.TempDir(), "realworld")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch name := e.Name(); {
		case name == "dist":
			if err := copyTree(filepath.Join(src, name), filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		case strings.HasPrefix(name, ".doppel"), name == ".git":
		default:
			symlink.Make(t, filepath.Join(src, name), filepath.Join(dir, name))
		}
	}
	if err := copyTree(filepath.Join(repoRoot, "examples", "public", "realworld"), dir); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(dir)
	}
	return dir
}

func replaceIn(t *testing.T, path, old, new string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(old)) {
		t.Fatalf("%s no longer contains %q", path, old)
	}
	if err := os.WriteFile(path, bytes.Replace(b, []byte(old), []byte(new), 1), 0o644); err != nil {
		t.Fatal(err)
	}
}

func publicLoop(t *testing.T, b backend, code, changed string, deterministic bool) (snapshotOut, diffOut) {
	e := &env{t: t, b: b, app: code, store: filepath.Join(t.TempDir(), "store")}
	base := e.snapshot("base")
	for _, f := range []string{"a", "b", "c", "d"} {
		e.fork("base", f)
	}
	for _, f := range []string{"a", "b", "c"} {
		e.run(f, "")
	}
	e.run("d", changed)
	raw := e.diff("a", "b")
	switch {
	case deterministic && !raw.Equal:
		t.Fatalf("same code should give an empty diff without a control fork: %+v", raw)
	case !deterministic && raw.Equal:
		t.Log("note: a and b are equal even without a control fork")
	}
	same := e.diff("a", "b", "--control", "c")
	different := e.diff("a", "d", "--control", "c")
	if !same.Equal {
		t.Fatalf("same code should give an empty diff with a control fork: %+v", same)
	}
	if different.Equal {
		t.Fatalf("the planted change should show: %+v", different)
	}
	return base, different
}

func TestPublicPocketBase(t *testing.T) {
	requirePublic(t)
	requireContainer(t)
	code := pocketbaseCode(t, "")
	changed := pocketbaseCode(t, `// New post titles are stored in upper case.
onRecordCreateRequest((e) => {
  e.record.set("title", e.record.get("title").toUpperCase());
  e.next();
}, "posts");
`)

	_, d := publicLoop(t, backend{"sqlite", "doppel.json"}, code, changed, true)
	if len(d.Database) != 1 || len(d.Calls)+len(d.Emails) != 0 || len(d.Responses) != 3 {
		t.Fatalf("want the post's row and its three responses: %+v", d)
	}
	row := d.Database[0]
	a, _ := row["a"].(map[string]any)
	b, _ := row["b"].(map[string]any)
	aRow, _ := a["row"].(map[string]any)
	bRow, _ := b["row"].(map[string]any)
	if row["table"] != "data.posts" || aRow["title"] != "Notes from the orchard" || bRow["title"] != "NOTES FROM THE ORCHARD" {
		t.Fatalf("want the post title change: %+v", row)
	}
}

func TestPublicRealWorld(t *testing.T) {
	requirePublic(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	requirePostgres(t)
	code := realworldCode(t, nil)
	changed := realworldCode(t, func(dir string) {
		replaceIn(t, filepath.Join(dir, "dist", "api", "src", "app", "routes", "article", "article.service.js"),
			"comment.create({\n    data: {\n      body,", "comment.create({\n    data: {\n      body: body.toUpperCase(),")
	})

	base, d := publicLoop(t, backend{"postgres", "doppel.json"}, code, changed, true)
	if base.Rows["User"] != 40 || base.Rows["Article"] != 200 || base.Rows["Comment"] != 400 {
		t.Fatalf("want 40 users, 200 articles and 400 comments in the RealWorld snapshot, got %v", base.Rows)
	}
	if len(d.Database)+len(d.Calls)+len(d.Emails) != 0 || len(d.Responses) != 1 {
		t.Fatalf("want only the comment response to change: %+v", d)
	}
	fields, _ := d.Responses[0]["fields"].([]any)
	f, _ := fields[0].(map[string]any)
	if len(fields) != 1 || f["path"] != "response.comment.body" || f["b"] != "LOVELY READ." {
		t.Fatalf("want response.comment.body upper-cased: %+v", d.Responses[0])
	}
}
