package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type fakeDockerContainer struct {
	summary dockerContainerSummary
	env     []string
	payload map[string]any
}

type fakeDocker struct {
	mu         sync.Mutex
	containers []fakeDockerContainer
	volumes    map[string]bool
	nextID     int
	creates    int
}

func newFakeDocker(t *testing.T) (*fakeDocker, *httptest.Server) {
	t.Helper()
	docker := &fakeDocker{volumes: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.41")
		docker.mu.Lock()
		defer docker.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			filters := r.URL.Query().Get("filters")
			managedOnly := strings.Contains(filters, devicePoolLabel+"=true")
			list := make([]dockerContainerSummary, 0, len(docker.containers))
			for _, container := range docker.containers {
				if managedOnly && container.summary.Labels[devicePoolLabel] != "true" {
					continue
				}
				list = append(list, container.summary)
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodPost && path == "/volumes/create":
			var payload struct {
				Name string `json:"Name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			docker.volumes[payload.Name] = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && path == "/containers/create":
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			name := r.URL.Query().Get("name")
			for _, container := range docker.containers {
				if container.summary.Names[0] == "/"+name {
					http.Error(w, "container name already in use", http.StatusConflict)
					return
				}
			}
			docker.nextID++
			id := "cid-" + string(rune('0'+docker.nextID))
			labels := map[string]string{}
			if raw, ok := payload["Labels"].(map[string]any); ok {
				for key, value := range raw {
					labels[key] = value.(string)
				}
			}
			env := []string{}
			if raw, ok := payload["Env"].([]any); ok {
				for _, value := range raw {
					env = append(env, value.(string))
				}
			}
			image, _ := payload["Image"].(string)
			docker.containers = append(docker.containers, fakeDockerContainer{
				summary: dockerContainerSummary{
					ID: id, Names: []string{"/" + name}, Image: image, State: "created",
					Status: "Created", Labels: labels,
				},
				env: env, payload: payload,
			})
			docker.creates++
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": id})
		case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/start"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/start")
			for index := range docker.containers {
				if docker.containers[index].summary.ID == id {
					docker.containers[index].summary.State = "running"
					docker.containers[index].summary.Status = "Up"
					w.WriteHeader(http.StatusNoContent)
					return
				}
			}
			http.NotFound(w, r)
		case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/"):
			id := strings.TrimPrefix(path, "/containers/")
			kept := docker.containers[:0]
			for _, container := range docker.containers {
				if container.summary.ID != id {
					kept = append(kept, container)
				}
			}
			docker.containers = kept
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasPrefix(path, "/volumes/"):
			delete(docker.volumes, strings.TrimPrefix(path, "/volumes/"))
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return docker, server
}

func importPoolAccount(t *testing.T, env *fakeCapyEnv, email, password, status string) AccountView {
	t.Helper()
	view, err := env.store.ImportAccountCredentials(Account{
		Name: email, Enabled: true, User: UserInfo{ID: "user_" + email, Email: email},
	}, "cookie-"+email, "")
	if err != nil {
		t.Fatalf("import %s: %v", email, err)
	}
	_, err = env.store.UpdateAccount(view.ID, func(account *Account) error {
		account.Status = status
		account.OrgID = "org_1"
		return nil
	})
	if err != nil {
		t.Fatalf("update %s: %v", email, err)
	}
	if password != "" {
		if err := env.store.SetAccountLoginPassword(view.ID, password); err != nil {
			t.Fatalf("set password %s: %v", email, err)
		}
	}
	return view
}

func TestDevicePoolReconcileStartsPoolAndSwitchesBannedAccount(t *testing.T) {
	env := newFakeCapyEnv(t)
	updated := env.config.Snapshot().Config
	updated.DevicePoolEnabled = boolPointer(true)
	updated.DevicePoolSize = 2
	updated.DeviceImage = "capy2api-device:latest"
	if err := env.config.Update(updated); err != nil {
		t.Fatalf("config update: %v", err)
	}
	first := importPoolAccount(t, env, "first@example.com", "pass-first", "active")
	if err := env.store.SetAccountProxy(first.ID, "http://127.0.0.1:8888"); err != nil {
		t.Fatalf("set proxy: %v", err)
	}
	second := importPoolAccount(t, env, "second@example.com", "pass-second", "active")
	third := importPoolAccount(t, env, "third@example.com", "pass-third", "active")
	importPoolAccount(t, env, "nopassword@example.com", "", "active")

	docker, server := newFakeDocker(t)
	docker.containers = append(docker.containers, fakeDockerContainer{summary: dockerContainerSummary{
		ID: "external", Names: []string{"/capy-device-test"}, Image: "thanatosxingyu/capy2api-device:latest",
		State: "running", Status: "Up", Labels: map[string]string{},
	}})
	t.Setenv("DOCKER_HOST", server.URL)
	pool := NewDevicePool(env.config, env.store, env.capy)
	pool.reconcile()

	status := pool.Status()
	if !status.DockerAvailable || status.Error != "" || !status.Enabled || status.Size != 2 || status.EligibleAccounts != 3 {
		t.Fatalf("unexpected device pool status: %+v", status)
	}
	if len(status.Containers) != 2 {
		t.Fatalf("containers = %+v, want 2", status.Containers)
	}
	managed := map[string]fakeDockerContainer{}
	for _, container := range docker.containers {
		if container.summary.Labels[devicePoolLabel] == "true" {
			managed[container.summary.Labels[devicePoolAccountLabel]] = container
		}
	}
	if len(managed) != 2 || managed[first.ID].summary.State != "running" || managed[second.ID].summary.State != "running" {
		t.Fatalf("unexpected managed containers: %+v", managed)
	}
	if !strings.Contains(strings.Join(managed[first.ID].env, "\n"), "CAPY_EMAIL=first@example.com") || !strings.Contains(strings.Join(managed[first.ID].env, "\n"), "CAPY_PASSWORD=pass-first") {
		t.Fatalf("container env missing credentials: %+v", managed[first.ID].env)
	}
	if !strings.Contains(strings.Join(managed[first.ID].env, "\n"), "CAPY_CDP_PORT=9234") {
		t.Fatalf("container env missing cdp port: %+v", managed[first.ID].env)
	}
	if !strings.Contains(strings.Join(managed[first.ID].env, "\n"), "CAPY_PROXY=http://host.docker.internal:8888") {
		t.Fatalf("container env missing translated account proxy: %+v", managed[first.ID].env)
	}
	if !docker.volumes[deviceVolumeName(first.ID)] || !docker.volumes[deviceVolumeName(second.ID)] {
		t.Fatalf("volumes were not created: %+v", docker.volumes)
	}
	bind, _ := managed[first.ID].payload["HostConfig"].(map[string]any)["Binds"].([]any)
	if len(bind) != 1 || bind[0] != deviceVolumeName(first.ID)+":/home/capy" {
		t.Fatalf("unexpected binds: %+v", managed[first.ID].payload["HostConfig"])
	}

	_, _ = env.store.UpdateAccount(first.ID, func(account *Account) error {
		account.Status = "banned"
		account.LastError = "suspended"
		return nil
	})
	pool.reconcile()
	status = pool.Status()
	if status.Error != "" || len(status.Containers) != 2 {
		t.Fatalf("unexpected status after ban: %+v", status)
	}
	managed = map[string]fakeDockerContainer{}
	externalFound := false
	for _, container := range docker.containers {
		if container.summary.ID == "external" {
			externalFound = true
			continue
		}
		if container.summary.Labels[devicePoolLabel] == "true" {
			managed[container.summary.Labels[devicePoolAccountLabel]] = container
		}
	}
	if !externalFound {
		t.Fatal("external unmanaged container was removed")
	}
	if _, ok := managed[first.ID]; ok {
		t.Fatal("banned account container was not removed")
	}
	if _, ok := managed[second.ID]; !ok {
		t.Fatal("existing healthy container was not kept")
	}
	if _, ok := managed[third.ID]; !ok {
		t.Fatal("next eligible account was not started")
	}
	if docker.volumes[deviceVolumeName(first.ID)] {
		t.Fatal("banned account volume was not removed")
	}
	if !docker.volumes[deviceVolumeName(third.ID)] {
		t.Fatal("replacement account volume was not created")
	}
	if docker.creates != 3 {
		t.Fatalf("container create calls = %d, want 3", docker.creates)
	}

	updated = env.config.Snapshot().Config
	updated.DevicePoolEnabled = boolPointer(false)
	if err := env.config.Update(updated); err != nil {
		t.Fatalf("config update disable: %v", err)
	}
	pool.reconcile()
	for _, container := range docker.containers {
		if container.summary.Labels[devicePoolLabel] == "true" {
			t.Fatalf("managed container remained after disabling pool: %+v", container.summary)
		}
	}
}

func boolPointer(value bool) *bool {
	return &value
}

func TestDeviceProxyURL(t *testing.T) {
	cases := map[string]string{
		"http://127.0.0.1:7897":            "http://host.docker.internal:7897",
		"http://localhost:7897":            "http://host.docker.internal:7897",
		"http://[::1]:7897":                "http://host.docker.internal:7897",
		"http://host.docker.internal:7897": "http://host.docker.internal:7897",
		"socks5://127.0.0.1:1080":          "socks5://host.docker.internal:1080",
		"":                                 "",
	}
	for input, want := range cases {
		if got := deviceProxyURL(input); got != want {
			t.Fatalf("deviceProxyURL(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestDevicePoolReplacesMissingAndRestartingContainers(t *testing.T) {
	env := newFakeCapyEnv(t)
	updated := env.config.Snapshot().Config
	updated.DevicePoolEnabled = boolPointer(true)
	updated.DevicePoolSize = 3
	updated.DeviceImage = "capy2api-device:latest"
	if err := env.config.Update(updated); err != nil {
		t.Fatalf("config update: %v", err)
	}
	for _, email := range []string{"one@example.com", "two@example.com", "three@example.com", "four@example.com"} {
		importPoolAccount(t, env, email, "pass-"+email, "active")
	}
	docker, server := newFakeDocker(t)
	t.Setenv("DOCKER_HOST", server.URL)
	pool := NewDevicePool(env.config, env.store, env.capy)
	pool.reconcile()
	status := pool.Status()
	if len(status.Containers) != 3 {
		t.Fatalf("initial containers = %d, want 3", len(status.Containers))
	}
	initialCreates := docker.creates
	docker.mu.Lock()
	removed := docker.containers[0]
	docker.containers = docker.containers[1:]
	docker.mu.Unlock()
	pool.reconcile()
	status = pool.Status()
	if len(status.Containers) != 3 {
		t.Fatalf("containers after missing replacement = %d, want 3", len(status.Containers))
	}
	if docker.creates != initialCreates+1 {
		t.Fatalf("create calls after missing replacement = %d, want %d", docker.creates, initialCreates+1)
	}
	foundReplacement := false
	for _, container := range docker.containers {
		if container.summary.ID != removed.summary.ID && container.summary.State == "running" {
			foundReplacement = true
			break
		}
	}
	if !foundReplacement {
		t.Fatalf("replacement container was not started: %+v", docker.containers)
	}
	docker.mu.Lock()
	docker.containers[0].summary.State = "restarting"
	docker.containers[0].summary.Status = "Restarting"
	docker.mu.Unlock()
	beforeRestartingCreates := docker.creates
	pool.reconcile()
	status = pool.Status()
	if len(status.Containers) != 3 {
		t.Fatalf("containers after restarting replacement = %d, want 3", len(status.Containers))
	}
	if docker.creates != beforeRestartingCreates+1 {
		t.Fatalf("create calls after restarting replacement = %d, want %d", docker.creates, beforeRestartingCreates+1)
	}
}

func TestNormalizeOutboundProxyURLWith(t *testing.T) {
	cases := []struct {
		input       string
		inContainer bool
		want        string
	}{
		{"http://127.0.0.1:7897", true, "http://host.docker.internal:7897"},
		{"http://127.0.0.1:7897", false, "http://127.0.0.1:7897"},
		{"http://localhost:7897", true, "http://host.docker.internal:7897"},
		{"http://host.docker.internal:7897", true, "http://host.docker.internal:7897"},
		{"", true, ""},
	}
	for _, testCase := range cases {
		if got := normalizeOutboundProxyURLWith(testCase.input, testCase.inContainer); got != testCase.want {
			t.Fatalf("normalizeOutboundProxyURLWith(%q, %v) = %q, want %q", testCase.input, testCase.inContainer, got, testCase.want)
		}
	}
}
