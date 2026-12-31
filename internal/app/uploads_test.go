package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/projectzip"
)

// uploadExecutor reads the project like the real one does.
type uploadExecutor struct {
	*fakeExecutor
	project []byte
}

func (u *uploadExecutor) Provision(ctx context.Context, t orchestrator.Target, s orchestrator.Site, log orchestrator.LogFunc) error {
	if s.Project != nil {
		content, err := io.ReadAll(s.Project)
		if err != nil {
			return err
		}
		u.project = content
	}
	return u.fakeExecutor.Provision(ctx, t, s, log)
}

func (s *session) upload(status int, files map[string]string) object {
	s.t.Helper()
	var body bytes.Buffer
	w := zip.NewWriter(&body)
	for name, content := range files {
		part, _ := w.Create(name)
		io.WriteString(part, content) //nolint:errcheck
	}
	w.Close()
	return s.send(status, &body)
}

func (s *session) send(status int, body io.Reader) object {
	s.t.Helper()
	res, err := s.http.Post(s.url+"/api/v1/uploads?name=toko%2F..%2Ftoko.zip", "application/zip", body)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]object
	json.NewDecoder(res.Body).Decode(&out) //nolint:errcheck
	if res.StatusCode != status {
		s.t.Fatalf("got %d, want %d: %v", res.StatusCode, status, out)
	}
	if status == http.StatusCreated {
		return out["data"]
	}
	return out["error"]
}

func stored(t *testing.T, e *env) int {
	t.Helper()
	files, err := os.ReadDir(e.app.Uploads.Dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range files {
		if !f.IsDir() { // photos
			n++
		}
	}
	return n
}

func TestDeployFromZip(t *testing.T) {
	exec := &uploadExecutor{}
	e := newEnvWith(t, func(a *App) {
		exec.fakeExecutor = a.Deployments.Executor.(*fakeExecutor)
		a.Deployments.Executor = exec
	})
	admin, client, other := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	e.anonymous().upload(401, nil)

	bad := client.upload(422, map[string]string{"index.html": "x", "setup.exe": "x"})
	problem := bad["problems"].([]any)[0].(object)
	if bad["code"] != "project_rejected" || problem["code"] != "program" || problem["path"] != "setup.exe" || stored(t, e) != 0 {
		t.Fatalf("unexpected answer %v, %d files kept", bad, stored(t, e))
	}
	up := client.upload(201, map[string]string{"index.html": "x"})
	if up["kind"] != "static" || up["file_name"] != "toko..toko.zip" {
		t.Fatalf("unexpected upload %v", up)
	}
	app := backend("api-budi")
	app["source_type"], app["repo_or_image"], app["upload_id"] = "zip_app", "", up["id"]
	order := object{"package_id": 4, "billing_cycle": "monthly", "app": app}
	if got := other.want(409, "POST", "/orders", order); got["code"] != "upload_missing" {
		t.Fatalf("another client's upload must not be usable: %v", got)
	}
	ids, inv := client.place(order)
	client.pay(inv)
	if d := admin.awaitStatus(ids[0], "active"); d["template_type"] != "zip_app" || d["repo_or_image"] != "toko..toko.zip" {
		t.Fatalf("unexpected deployment %v", d)
	}
	if !bytes.HasPrefix(exec.project, []byte("\x1f\x8b")) {
		t.Fatal("the node did not get the project")
	}

	// A new version replaces the old one, and unused uploads go away.
	path := fmt.Sprintf("/deployments/%d", ids[0])
	if got := client.want(200, "GET", path+"/app", nil); got["upload"].(object)["id"] != up["id"] {
		t.Fatalf("unexpected settings %v", got)
	}
	for range 7 {
		up = client.upload(201, map[string]string{"index.html": "new"})
	}
	if n := stored(t, e); n != 6 {
		t.Fatalf("got %d stored uploads, want the used one and 5 more", n)
	}
	client.want(200, "PUT", path+"/app", object{"source_type": "zip_app", "upload_id": up["id"], "container_port": 8080, "env": []object{}})
	client.awaitUpdate(path, "none")

	// A project that changed on disk after its check is not deployed.
	files, _ := os.ReadDir(e.app.Uploads.Dir)
	for _, f := range files {
		os.WriteFile(e.app.Uploads.Dir+"/"+f.Name(), []byte("changed"), 0o600) //nolint:errcheck
	}
	client.want(202, "POST", path+"/redeploy", nil)
	admin.awaitStatus(ids[0], "failed")

	// Going back to an image lets go of the upload.
	client.want(200, "PUT", path+"/app", object{"source_type": "docker_app", "repo_or_image": "nginx", "container_port": 80, "env": []object{}})
	if got := client.want(200, "GET", path+"/app", nil); got["upload"] != nil {
		t.Fatalf("unexpected settings %v", got)
	}
}

func TestUploadLimits(t *testing.T) {
	e := newEnv(t)
	client := e.client("budi@example.com")
	if got := client.send(422, bytes.NewReader(make([]byte, projectzip.MaxUpload+1))); got["code"] != "upload_too_large" {
		t.Fatalf("unexpected answer %v", got)
	}
	// Nothing is accepted while the scanner is away.
	e.app.Uploads.Scanner = projectzip.ClamAV{Addr: "127.0.0.1:1"}
	if got := client.upload(503, map[string]string{"index.html": "x"}); got["code"] != "check_failed" || stored(t, e) != 0 {
		t.Fatalf("unexpected answer %v", got)
	}
	e.app.Uploads.Enabled = false
	if got := client.upload(503, map[string]string{"index.html": "x"}); got["code"] != "uploads_unavailable" {
		t.Fatalf("unexpected answer %v", got)
	}
	if err := e.app.Uploads.Sweep(context.Background()); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
