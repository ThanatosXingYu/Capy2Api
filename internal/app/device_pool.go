package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	devicePoolLabel          = "capy2api.device-pool"
	devicePoolAccountLabel   = "capy2api.account-id"
	devicePoolReconcileEvery = 5 * time.Second
	devicePoolSyncFreshEvery = 15 * time.Second
	devicePoolSyncIdleEvery  = 60 * time.Second
	devicePoolDemandTTL      = 5 * time.Minute
)

type DevicePoolContainer struct {
	AccountID   string `json:"account_id"`
	AccountName string `json:"account_name,omitempty"`
	Email       string `json:"email,omitempty"`
	ContainerID string `json:"container_id"`
	Name        string `json:"name"`
	Image       string `json:"image"`
	State       string `json:"state"`
	Status      string `json:"status"`
	Running     bool   `json:"running"`
}

type DevicePoolStatus struct {
	Enabled          bool                  `json:"enabled"`
	Size             int                   `json:"size"`
	Image            string                `json:"image"`
	DockerAvailable  bool                  `json:"docker_available"`
	Error            string                `json:"error,omitempty"`
	Containers       []DevicePoolContainer `json:"containers"`
	EligibleAccounts int                   `json:"eligible_accounts"`
	UpdatedAt        time.Time             `json:"updated_at"`
}

type dockerContainerSummary struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Image  string            `json:"Image"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
}

type dockerCreateResponse struct {
	ID string `json:"Id"`
}

type dockerAPI struct {
	client  *http.Client
	baseURL string
}

func newDockerAPI() *dockerAPI {
	host := strings.TrimSpace(os.Getenv("DOCKER_HOST"))
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	switch {
	case strings.HasPrefix(host, "unix://"):
		socket := strings.TrimPrefix(host, "unix://")
		dialer := &net.Dialer{Timeout: 10 * time.Second}
		transport := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socket)
			},
		}
		return &dockerAPI{client: &http.Client{Transport: transport, Timeout: 30 * time.Second}, baseURL: "http://docker"}
	case strings.HasPrefix(host, "tcp://"):
		return &dockerAPI{client: &http.Client{Timeout: 30 * time.Second}, baseURL: "http://" + strings.TrimPrefix(host, "tcp://")}
	case strings.HasPrefix(host, "http://") || strings.HasPrefix(host, "https://"):
		return &dockerAPI{client: &http.Client{Timeout: 30 * time.Second}, baseURL: strings.TrimRight(host, "/")}
	default:
		return &dockerAPI{client: &http.Client{Timeout: 30 * time.Second}, baseURL: "http://" + host}
	}
}

func (d *dockerAPI) do(ctx context.Context, method, path string, payload, out any) error {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, d.baseURL+"/v1.41"+path, body)
	if err != nil {
		return err
	}
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := d.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode >= 400 {
		message := strings.TrimSpace(string(data))
		if len(message) > 300 {
			message = message[:300]
		}
		return fmt.Errorf("Docker API %s %s returned %d: %s", method, path, response.StatusCode, message)
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode Docker API response: %w", err)
		}
	}
	return nil
}

func (d *dockerAPI) listManagedContainers(ctx context.Context) ([]dockerContainerSummary, error) {
	filters, err := json.Marshal(map[string][]string{"label": {devicePoolLabel + "=true"}})
	if err != nil {
		return nil, err
	}
	var containers []dockerContainerSummary
	if err := d.do(ctx, http.MethodGet, "/containers/json?all=1&filters="+url.QueryEscape(string(filters)), nil, &containers); err != nil {
		return nil, err
	}
	return containers, nil
}

func (d *dockerAPI) ensureVolume(ctx context.Context, name, accountID string) error {
	payload := map[string]any{
		"Name":   name,
		"Labels": map[string]string{devicePoolLabel: "true", devicePoolAccountLabel: accountID},
	}
	if err := d.do(ctx, http.MethodPost, "/volumes/create", payload, nil); err != nil && !strings.Contains(strings.ToLower(err.Error()), "already exists") {
		return err
	}
	return nil
}

func (d *dockerAPI) createContainer(ctx context.Context, name, image string, env []string, accountID, volume string) (string, error) {
	payload := map[string]any{
		"Image":  image,
		"Env":    env,
		"Labels": map[string]string{devicePoolLabel: "true", devicePoolAccountLabel: accountID},
		"HostConfig": map[string]any{
			"RestartPolicy": map[string]any{"Name": "unless-stopped"},
			"Binds":         []string{volume + ":/home/capy"},
		},
	}
	var response dockerCreateResponse
	if err := d.do(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(name), payload, &response); err != nil {
		return "", err
	}
	return response.ID, nil
}

func (d *dockerAPI) startContainer(ctx context.Context, id string) error {
	return d.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil, nil)
}

func (d *dockerAPI) removeContainer(ctx context.Context, id string) error {
	err := d.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id)+"?force=1", nil, nil)
	if err != nil && strings.Contains(err.Error(), "returned 404") {
		return nil
	}
	return err
}

func (d *dockerAPI) removeVolume(ctx context.Context, name string) error {
	err := d.do(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name)+"?force=1", nil, nil)
	if err != nil && strings.Contains(err.Error(), "returned 404") {
		return nil
	}
	return err
}

type DevicePool struct {
	config *ConfigManager
	store  *Store
	capy   *CapyClient
	docker *dockerAPI

	stop    chan struct{}
	done    chan struct{}
	trigger chan struct{}
	once    sync.Once

	mu        sync.Mutex
	status    DevicePoolStatus
	startedAt map[string]time.Time
	lastSync  map[string]time.Time
	priority  map[string]time.Time

	reconcileMu sync.Mutex
}

func NewDevicePool(config *ConfigManager, store *Store, capy *CapyClient) *DevicePool {
	return &DevicePool{
		config: config, store: store, capy: capy, docker: newDockerAPI(),
		stop: make(chan struct{}), done: make(chan struct{}), trigger: make(chan struct{}, 1),
		startedAt: map[string]time.Time{}, lastSync: map[string]time.Time{}, priority: map[string]time.Time{},
	}
}

func (p *DevicePool) Start() {
	go func() {
		defer close(p.done)
		p.reconcile()
		ticker := time.NewTicker(devicePoolReconcileEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				p.reconcile()
			case <-p.trigger:
				p.reconcile()
			case <-p.stop:
				return
			}
		}
	}()
}

func (p *DevicePool) Close() {
	p.once.Do(func() { close(p.stop) })
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
	}
}

func (p *DevicePool) Trigger() {
	if p == nil {
		return
	}
	select {
	case p.trigger <- struct{}{}:
	default:
	}
}

func (p *DevicePool) EnsureModelDevice(modelID string, requireToolCapable bool) bool {
	if p == nil {
		return false
	}
	modelID = strings.TrimSpace(modelID)
	if modelID == "" || !devicePoolEnabled(p.config.Snapshot().Config) {
		return false
	}
	if status := p.Status(); strings.Contains(status.Error, "Docker Socket 不可用") {
		return false
	}
	now := time.Now()
	for _, account := range p.store.Accounts() {
		if !devicePoolAccountEligible(account) {
			continue
		}
		if requireToolCapable && account.ToolCapable != nil && !*account.ToolCapable {
			continue
		}
		if _, err := p.store.AccountLoginPassword(account.ID); err != nil {
			continue
		}
		hasModel := false
		for _, model := range account.Models {
			if model.ID == modelID && model.Unavailable == "" {
				hasModel = true
				break
			}
		}
		if !hasModel || accountHasConnectedDevice(account) {
			continue
		}
		p.mu.Lock()
		p.priority[account.ID] = now.Add(devicePoolDemandTTL)
		p.mu.Unlock()
		p.Trigger()
		return true
	}
	return false
}

func (p *DevicePool) Status() DevicePoolStatus {
	snapshot := p.config.Snapshot()
	p.mu.Lock()
	defer p.mu.Unlock()
	status := p.status
	status.Enabled = devicePoolEnabled(snapshot.Config)
	status.Size = snapshot.DevicePoolSize
	status.Image = snapshot.DeviceImage
	status.Containers = append([]DevicePoolContainer{}, p.status.Containers...)
	if status.UpdatedAt.IsZero() {
		status.UpdatedAt = time.Now().UTC()
	}
	return status
}

func (p *DevicePool) setStatus(status DevicePoolStatus) {
	p.mu.Lock()
	p.status = status
	p.mu.Unlock()
}

func (p *DevicePool) markStarted(accountID string, at time.Time) {
	p.mu.Lock()
	p.startedAt[accountID] = at
	delete(p.lastSync, accountID)
	p.mu.Unlock()
}

func (p *DevicePool) forgetAccount(accountID string) {
	if accountID == "" {
		return
	}
	p.mu.Lock()
	delete(p.startedAt, accountID)
	delete(p.lastSync, accountID)
	delete(p.priority, accountID)
	p.mu.Unlock()
}

func deviceContainerName(accountID string) string {
	return "capy2api-device-" + accountID
}

func deviceVolumeName(accountID string) string {
	return "capy2api-device-" + accountID + "-home"
}

func deviceContainerDisplayName(container dockerContainerSummary) string {
	if len(container.Names) > 0 {
		return strings.TrimPrefix(container.Names[0], "/")
	}
	return container.ID
}

func dockerImageMatches(current, desired string) bool {
	current = strings.TrimPrefix(strings.TrimSpace(current), "docker.io/library/")
	desired = strings.TrimPrefix(strings.TrimSpace(desired), "docker.io/library/")
	if current == "" || current == desired || strings.HasPrefix(current, "sha256:") {
		return true
	}
	if !strings.Contains(current, ":") && desired == current+":latest" {
		return true
	}
	return false
}

func devicePoolAccountEligible(account AccountView) bool {
	if !account.Enabled || account.Status != "active" {
		return false
	}
	if strings.TrimSpace(account.User.Email) == "" || strings.TrimSpace(account.OrgID) == "" {
		return false
	}
	return !accountViewIsBanned(account)
}

func accountHasConnectedDevice(account AccountView) bool {
	for _, device := range account.Devices {
		if device.Connected {
			return true
		}
	}
	return false
}

func accountHasAdsModel(account AccountView) bool {
	for _, model := range account.Models {
		if model.Ads && model.Unavailable == "" {
			return true
		}
	}
	return false
}

func devicePoolModelRarity(accounts []AccountView) map[string]int {
	counts := map[string]int{}
	for _, account := range accounts {
		seen := map[string]bool{}
		for _, model := range account.Models {
			if model.ID == "" || model.Unavailable != "" || seen[model.ID] {
				continue
			}
			seen[model.ID] = true
			counts[model.ID]++
		}
	}
	scores := make(map[string]int, len(accounts))
	for _, account := range accounts {
		score := len(accounts) + 1
		for _, model := range account.Models {
			if model.ID == "" || model.Unavailable != "" {
				continue
			}
			if count := counts[model.ID]; count > 0 && count < score {
				score = count
			}
		}
		scores[account.ID] = score
	}
	return scores
}

func (p *DevicePool) removeManagedContainer(ctx context.Context, container dockerContainerSummary, removeVolume bool, reason string) {
	accountID := strings.TrimSpace(container.Labels[devicePoolAccountLabel])
	if err := p.docker.removeContainer(ctx, container.ID); err != nil {
		log.Printf("device pool remove container %s: %v", container.ID, err)
	}
	if removeVolume && accountID != "" {
		if err := p.docker.removeVolume(ctx, deviceVolumeName(accountID)); err != nil {
			log.Printf("device pool remove volume for %s: %v", accountID, err)
		}
	}
	p.forgetAccount(accountID)
	log.Printf("device pool removed container %s (%s)", deviceContainerDisplayName(container), reason)
	p.Trigger()
}

func deviceProxyURL(proxy string) string {
	trimmed := strings.TrimSpace(proxy)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return trimmed
	}
	if port := parsed.Port(); port != "" {
		parsed.Host = "host.docker.internal:" + port
	} else {
		parsed.Host = "host.docker.internal"
	}
	return parsed.String()
}

func (p *DevicePool) reconcile() {
	p.reconcileMu.Lock()
	defer p.reconcileMu.Unlock()

	snapshot := p.config.Snapshot()
	enabled := devicePoolEnabled(snapshot.Config)
	size := snapshot.DevicePoolSize
	image := strings.TrimSpace(snapshot.DeviceImage)
	now := time.Now().UTC()
	status := DevicePoolStatus{
		Enabled: enabled, Size: size, Image: image, UpdatedAt: now,
		Containers: []DevicePoolContainer{},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	containers, err := p.docker.listManagedContainers(ctx)
	if err != nil {
		status.Error = "Docker Socket 不可用: " + err.Error()
		p.setStatus(status)
		return
	}
	status.DockerAvailable = true
	if !enabled {
		for _, container := range containers {
			p.removeManagedContainer(ctx, container, false, "device pool disabled")
		}
		p.setStatus(status)
		return
	}

	accounts := p.store.Accounts()
	accountByID := make(map[string]AccountView, len(accounts))
	for _, account := range accounts {
		accountByID[account.ID] = account
	}
	existing := map[string]dockerContainerSummary{}
	for _, container := range containers {
		accountID := strings.TrimSpace(container.Labels[devicePoolAccountLabel])
		if accountID == "" {
			p.removeManagedContainer(ctx, container, false, "missing account label")
			continue
		}
		if _, duplicate := existing[accountID]; duplicate {
			p.removeManagedContainer(ctx, container, false, "duplicate container")
			continue
		}
		account, exists := accountByID[accountID]
		if !exists {
			p.removeManagedContainer(ctx, container, true, "account removed")
			continue
		}
		if accountViewIsBanned(account) {
			p.removeManagedContainer(ctx, container, true, "account banned")
			continue
		}
		if !devicePoolAccountEligible(account) {
			p.removeManagedContainer(ctx, container, false, "account not schedulable")
			continue
		}
		if !dockerImageMatches(container.Image, image) {
			p.removeManagedContainer(ctx, container, false, "image changed")
			continue
		}
		existing[accountID] = container
	}

	eligible := make([]AccountView, 0, len(accounts))
	eligibleIDs := map[string]bool{}
	for _, account := range accounts {
		if !devicePoolAccountEligible(account) {
			continue
		}
		if _, err := p.store.AccountLoginPassword(account.ID); err != nil {
			continue
		}
		eligible = append(eligible, account)
		eligibleIDs[account.ID] = true
	}
	status.EligibleAccounts = len(eligible)
	for accountID, container := range existing {
		if !eligibleIDs[accountID] {
			p.removeManagedContainer(ctx, container, false, "account not eligible")
			delete(existing, accountID)
		}
	}

	p.mu.Lock()
	for accountID, expires := range p.priority {
		if now.After(expires) {
			delete(p.priority, accountID)
		}
	}
	priorityIDs := make(map[string]bool, len(p.priority))
	for accountID := range p.priority {
		priorityIDs[accountID] = true
	}
	p.mu.Unlock()
	priorityCount := 0
	for accountID := range priorityIDs {
		if eligibleIDs[accountID] {
			priorityCount++
		}
	}
	maxTarget := size
	if priorityCount > 0 {
		maxTarget = size + 3
	}

	rarity := devicePoolModelRarity(eligible)
	ranked := append([]AccountView(nil), eligible...)
	sort.SliceStable(ranked, func(i, j int) bool {
		leftAds := accountHasAdsModel(ranked[i])
		rightAds := accountHasAdsModel(ranked[j])
		if leftAds != rightAds {
			return leftAds
		}
		leftRarity, rightRarity := rarity[ranked[i].ID], rarity[ranked[j].ID]
		if leftRarity != rightRarity {
			return leftRarity < rightRarity
		}
		_, leftExisting := existing[ranked[i].ID]
		_, rightExisting := existing[ranked[j].ID]
		if leftExisting != rightExisting {
			return leftExisting
		}
		leftConnected := accountHasConnectedDevice(ranked[i])
		rightConnected := accountHasConnectedDevice(ranked[j])
		if leftConnected != rightConnected {
			return leftConnected
		}
		return ranked[i].CreatedAt.Before(ranked[j].CreatedAt)
	})

	target := make([]AccountView, 0, maxTarget)
	selected := map[string]bool{}
	for _, account := range accounts {
		if len(target) >= maxTarget {
			break
		}
		if !priorityIDs[account.ID] || !eligibleIDs[account.ID] {
			continue
		}
		target = append(target, account)
		selected[account.ID] = true
	}
	if priorityCount > 0 {
		for _, account := range ranked {
			if len(target) >= maxTarget {
				break
			}
			if selected[account.ID] {
				continue
			}
			if _, ok := existing[account.ID]; ok {
				target = append(target, account)
				selected[account.ID] = true
			}
		}
	}
	for _, account := range ranked {
		if len(target) >= size {
			break
		}
		if selected[account.ID] {
			continue
		}
		target = append(target, account)
		selected[account.ID] = true
	}
	for accountID, container := range existing {
		if !selected[accountID] {
			p.removeManagedContainer(ctx, container, false, "pool size exceeded")
			delete(existing, accountID)
		}
	}

	for _, account := range target {
		container, hasExisting := existing[account.ID]
		if hasExisting {
			state := container.State
			if state == "restarting" {
				p.removeManagedContainer(ctx, container, false, "container restarting")
				delete(existing, account.ID)
				hasExisting = false
			} else {
				running := state == "running"
				if !running {
					if err := p.docker.startContainer(ctx, container.ID); err != nil {
						log.Printf("device pool start container %s: %v", container.ID, err)
						p.removeManagedContainer(ctx, container, false, "container failed to start")
						delete(existing, account.ID)
						hasExisting = false
					} else {
						state = "running"
						running = true
					}
				}
				if hasExisting {
					status.Containers = append(status.Containers, DevicePoolContainer{
						AccountID: account.ID, AccountName: account.Name, Email: account.User.Email,
						ContainerID: container.ID, Name: deviceContainerDisplayName(container),
						Image: container.Image, State: state, Status: container.Status, Running: running,
					})
					continue
				}
			}
		}
		email := strings.TrimSpace(account.User.Email)
		password, err := p.store.AccountLoginPassword(account.ID)
		if err != nil {
			continue
		}
		volume := deviceVolumeName(account.ID)
		if err := p.docker.ensureVolume(ctx, volume, account.ID); err != nil {
			log.Printf("device pool create volume for %s: %v", account.ID, err)
			status.Error = "创建设备数据卷失败: " + err.Error()
			continue
		}
		env := []string{
			"CAPY_EMAIL=" + email,
			"CAPY_PASSWORD=" + password,
			"CAPY_CDP_PORT=9234",
			"TZ=Asia/Shanghai",
		}
		proxy := ""
		if accountProxy, err := p.store.AccountProxy(account.ID); err == nil {
			proxy = strings.TrimSpace(accountProxy)
		}
		if proxy == "" {
			proxy = strings.TrimSpace(snapshot.ProxyURL)
		}
		if proxy != "" {
			env = append(env, "CAPY_PROXY="+deviceProxyURL(proxy))
		}
		containerID, err := p.docker.createContainer(ctx, deviceContainerName(account.ID), image, env, account.ID, volume)
		if err != nil {
			log.Printf("device pool create container for %s: %v", account.ID, err)
			status.Error = "创建设备容器失败: " + err.Error()
			continue
		}
		if err := p.docker.startContainer(ctx, containerID); err != nil {
			log.Printf("device pool start container for %s: %v", account.ID, err)
			status.Error = "启动设备容器失败: " + err.Error()
		}
		p.markStarted(account.ID, now)
		status.Containers = append(status.Containers, DevicePoolContainer{
			AccountID: account.ID, AccountName: account.Name, Email: email,
			ContainerID: containerID, Name: deviceContainerName(account.ID),
			Image: image, State: "running", Status: "刚启动", Running: true,
		})
	}
	p.setStatus(status)
	p.scheduleSyncs(target, accountByID, now)
}

func (p *DevicePool) scheduleSyncs(target []AccountView, accountByID map[string]AccountView, now time.Time) {
	p.mu.Lock()
	due := make([]string, 0, len(target))
	for _, account := range target {
		started := p.startedAt[account.ID]
		if !started.IsZero() && now.Sub(started) < 8*time.Second {
			continue
		}
		interval := devicePoolSyncFreshEvery
		if accountHasConnectedDevice(account) {
			interval = devicePoolSyncIdleEvery
		}
		last := p.lastSync[account.ID]
		if !last.IsZero() && now.Sub(last) < interval {
			continue
		}
		p.lastSync[account.ID] = now
		due = append(due, account.ID)
	}
	p.mu.Unlock()
	for _, accountID := range due {
		if _, ok := accountByID[accountID]; !ok {
			continue
		}
		go func(id string) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if _, err := p.capy.Sync(ctx, id); err != nil {
				log.Printf("device pool sync account %s: %v", id, err)
			}
		}(accountID)
	}
}
