package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/wxops/wxops-portal-v2/internal/auth"
	"github.com/wxops/wxops-portal-v2/internal/catalog"
	"github.com/wxops/wxops-portal-v2/internal/config"
	"github.com/wxops/wxops-portal-v2/internal/gitea"
	"github.com/wxops/wxops-portal-v2/internal/vault"
)

// These tests drive the real handlers against fake Gitea and Vault servers and
// assert on what reached them: a refusal only counts if nothing was written.

const existingComponent = `apiVersion: backstage.io/v1alpha1
kind: Component
metadata:
  name: rocket-api
spec:
  type: service
  lifecycle: experimental
  owner: group:rocket-team
`

type writeLog struct {
	mu      sync.Mutex
	entries []string
}

func (l *writeLog) add(r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, r.Method+" "+r.URL.Path)
}

func (l *writeLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.entries...)
}

// fakeGiteaServer records every write. Repository and project-config lookups
// succeed; every other read is a 404, as for a file that does not exist yet.
func fakeGiteaServer(t *testing.T, writes *writeLog) *gitea.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != http.MethodGet:
			writes.add(r)
			_, _ = w.Write([]byte(`{"content":{"sha":"x"},"id":1,"number":1}`))
		case strings.HasSuffix(r.URL.Path, "/labels"):
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(r.URL.Path, "/rocket-api"), strings.HasSuffix(r.URL.Path, "/xtenant-app.yaml"):
			_, _ = w.Write([]byte(`{"content":"eA=="}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return gitea.New(srv.URL, "token", "platform", "gitops-infra")
}

func testGitopsConfig() *config.Config {
	return &config.Config{GiteaCatalogOwner: "platform", GiteaCatalogRepo: "gitops-infra", GiteaCatalogPath: "service-catalog"}
}

func newTestCatalogHandler(t *testing.T, writes *writeLog) *CatalogHandler {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "components", "rocket-api.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(existingComponent), 0o644); err != nil {
		t.Fatal(err)
	}
	store := catalog.NewStore(catalog.NewLocalReader(dir), "")
	return NewCatalogHandler(store, nil, fakeGiteaServer(t, writes), testGitopsConfig())
}

func callAs(h gin.HandlerFunc, body any, groups []string, params gin.Params) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	raw, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/", strings.NewReader(string(raw)))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = params
	auth.SetSession(c, &auth.Session{Username: "tester", Groups: groups})
	h(c)
	return w
}

func entityBody(kind, name string, spec map[string]any) map[string]any {
	return map[string]any{
		"apiVersion": "backstage.io/v1alpha1",
		"kind":       kind,
		"metadata":   map[string]any{"name": name},
		"spec":       spec,
	}
}

func componentSpec(lifecycle, owner string) map[string]any {
	return map[string]any{"type": "service", "lifecycle": lifecycle, "owner": owner}
}

func TestUpdateEntityAccessControl(t *testing.T) {
	var (
		member   = []string{"rocket-team"}
		outsider = []string{"other-team"}
		platform = []string{"platform-team"}
		doc      = entityBody("Doc", "new-doc", map[string]any{"owner": "group:rocket-team", "docType": "adr"})
	)

	tests := []struct {
		name      string
		kind      string
		entity    string
		body      map[string]any
		groups    []string
		wantCode  int
		wantWrite bool
	}{
		{name: "outsider cannot create a Doc by updating one that does not exist", kind: "Doc", entity: "new-doc", body: doc, groups: outsider, wantCode: http.StatusNotFound},
		{name: "update never creates, even for the owning team", kind: "Doc", entity: "new-doc", body: doc, groups: member, wantCode: http.StatusNotFound},
		{name: "outsider cannot edit another team's entity", kind: "Component", entity: "rocket-api", body: entityBody("Component", "rocket-api", componentSpec("experimental", "group:rocket-team")), groups: outsider, wantCode: http.StatusForbidden},
		{name: "member can edit and leave lifecycle unchanged", kind: "Component", entity: "rocket-api", body: entityBody("Component", "rocket-api", componentSpec("experimental", "group:rocket-team")), groups: member, wantCode: http.StatusOK, wantWrite: true},
		{name: "the UI's bare owner name is the same owner", kind: "Component", entity: "rocket-api", body: entityBody("Component", "rocket-api", componentSpec("experimental", "rocket-team")), groups: member, wantCode: http.StatusOK, wantWrite: true},
		{name: "member cannot set lifecycle to production", kind: "Component", entity: "rocket-api", body: entityBody("Component", "rocket-api", componentSpec("production", "group:rocket-team")), groups: member, wantCode: http.StatusForbidden},
		{name: "platform-team cannot edit lifecycle directly either", kind: "Component", entity: "rocket-api", body: entityBody("Component", "rocket-api", componentSpec("production", "group:rocket-team")), groups: platform, wantCode: http.StatusForbidden},
		{name: "member cannot move an entity to a team they are not in", kind: "Component", entity: "rocket-api", body: entityBody("Component", "rocket-api", componentSpec("experimental", "group:other-team")), groups: member, wantCode: http.StatusForbidden},
		{name: "platform-team can move an entity between teams", kind: "Component", entity: "rocket-api", body: entityBody("Component", "rocket-api", componentSpec("experimental", "group:other-team")), groups: platform, wantCode: http.StatusOK, wantWrite: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writes := &writeLog{}
			h := newTestCatalogHandler(t, writes)
			w := callAs(h.UpdateEntity, tt.body, tt.groups, gin.Params{{Key: "kind", Value: tt.kind}, {Key: "name", Value: tt.entity}})

			if w.Code != tt.wantCode {
				t.Errorf("status = %d, want %d; body: %s", w.Code, tt.wantCode, w.Body.String())
			}
			if got := writes.all(); (len(got) > 0) != tt.wantWrite {
				t.Errorf("writes to Gitea = %q, wantWrite = %v", got, tt.wantWrite)
			}
		})
	}
}

func TestUpdateSecretsPathValidation(t *testing.T) {
	var (
		member   = []string{"rocket-team"}
		platform = []string{"platform-team"}
	)

	tests := []struct {
		name      string
		team      string
		appName   string
		targetEnv string
		groups    []string
		wantCode  int
		wantPath  string // empty means Vault must not be called
	}{
		{name: "empty environment defaults to dev", team: "rocket-team", appName: "rocket-api", targetEnv: "", groups: member, wantCode: http.StatusOK, wantPath: "PUT /v1/secret/data/rocket-team/rocket-api/dev/env"},
		{name: "dev", team: "rocket-team", appName: "rocket-api", targetEnv: "dev", groups: member, wantCode: http.StatusOK, wantPath: "PUT /v1/secret/data/rocket-team/rocket-api/dev/env"},
		{name: "staging", team: "rocket-team", appName: "rocket-api", targetEnv: "staging", groups: platform, wantCode: http.StatusOK, wantPath: "PUT /v1/secret/data/rocket-team/rocket-api/staging/env"},
		{name: "production", team: "rocket-team", appName: "rocket-api", targetEnv: "production", groups: platform, wantCode: http.StatusOK, wantPath: "PUT /v1/secret/data/rocket-team/rocket-api/production/env"},
		{name: "unknown environment", team: "rocket-team", appName: "rocket-api", targetEnv: "qa", groups: member, wantCode: http.StatusBadRequest},
		{name: "traversal in environment", team: "rocket-team", appName: "rocket-api", targetEnv: "x/../../../other-team/other-app/production", groups: member, wantCode: http.StatusBadRequest},
		{name: "traversal in app name", team: "rocket-team", appName: "../other-team/rocket-api", targetEnv: "dev", groups: member, wantCode: http.StatusBadRequest},
		{name: "dot-dot app name", team: "rocket-team", appName: "..", targetEnv: "dev", groups: member, wantCode: http.StatusBadRequest},
		{name: "traversal in team, even from platform-team", team: "rocket-team/../other-team", appName: "rocket-api", targetEnv: "dev", groups: platform, wantCode: http.StatusBadRequest},
		{name: "outsider is still refused", team: "rocket-team", appName: "rocket-api", targetEnv: "dev", groups: []string{"other-team"}, wantCode: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vaultCalls := &writeLog{}
			vaultSrv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				vaultCalls.add(r)
			}))
			defer vaultSrv.Close()

			h := &ScaffoldHandler{
				giteaClient: fakeGiteaServer(t, &writeLog{}),
				vaultClient: vault.New(vaultSrv.URL, "token", "secret"),
				cfg:         testGitopsConfig(),
			}
			body := map[string]any{
				"team":      tt.team,
				"appName":   tt.appName,
				"targetEnv": tt.targetEnv,
				"envVars":   []map[string]string{{"key": "K", "value": "v"}},
			}
			w := callAs(h.UpdateSecrets, body, tt.groups, nil)

			if w.Code != tt.wantCode {
				t.Errorf("status = %d, want %d; body: %s", w.Code, tt.wantCode, w.Body.String())
			}
			got := strings.Join(vaultCalls.all(), ",")
			if got != tt.wantPath {
				t.Errorf("Vault calls = %q, want %q", got, tt.wantPath)
			}
		})
	}
}
