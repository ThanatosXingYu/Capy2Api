package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxAccountJobItems = 100

var ErrAccountJobRunning = errors.New("已有账号任务正在运行，请等待当前任务完成")

type AccountJobItem struct {
	Email     string    `json:"email"`
	Password  string    `json:"password,omitempty"`
	Name      string    `json:"name,omitempty"`
	Note      string    `json:"note,omitempty"`
	Proxy     string    `json:"proxy,omitempty"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	AccountID string    `json:"account_id,omitempty"`
	User      *UserInfo `json:"user,omitempty"`
	OrgID     string    `json:"org_id,omitempty"`
	Models    int       `json:"models,omitempty"`
	Devices   int       `json:"devices,omitempty"`
}

type AccountJob struct {
	ID         string           `json:"id"`
	Type       string           `json:"type"`
	Status     string           `json:"status"`
	Total      int              `json:"total"`
	Completed  int              `json:"completed"`
	Succeeded  int              `json:"succeeded"`
	Failed     int              `json:"failed"`
	CreatedAt  time.Time        `json:"created_at"`
	FinishedAt *time.Time       `json:"finished_at,omitempty"`
	Items      []AccountJobItem `json:"items"`
	Error      string           `json:"error,omitempty"`
}

type AccountJobManager struct {
	mu      sync.Mutex
	jobs    map[string]*AccountJob
	order   []string
	running bool
	service *RegistrationService
	dataDir string
}

func NewAccountJobManager(service *RegistrationService, dataDir string) *AccountJobManager {
	manager := &AccountJobManager{jobs: map[string]*AccountJob{}, service: service, dataDir: strings.TrimSpace(dataDir)}
	manager.load()
	return manager
}

func (m *AccountJobManager) jobsDir() string {
	if m.dataDir == "" {
		return ""
	}
	return filepath.Join(m.dataDir, "account-jobs")
}

func (m *AccountJobManager) load() {
	dir := m.jobsDir()
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	loaded := make([]*AccountJob, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		var job AccountJob
		if err := json.Unmarshal(data, &job); err != nil || job.ID == "" {
			continue
		}
		if job.Status == "running" {
			finished := time.Now().UTC()
			job.Status = "failed"
			job.Error = "服务重启，任务已中断"
			job.FinishedAt = &finished
			job.Completed = job.Total
			job.Failed = job.Total - job.Succeeded
			for index := range job.Items {
				if job.Items[index].Status == "pending" || job.Items[index].Status == "running" {
					job.Items[index].Status = "failed"
					job.Items[index].Error = "服务重启，任务已中断"
				}
			}
		}
		loaded = append(loaded, &job)
	}
	sort.Slice(loaded, func(i, j int) bool { return loaded[i].CreatedAt.Before(loaded[j].CreatedAt) })
	if len(loaded) > 50 {
		loaded = loaded[len(loaded)-50:]
	}
	for _, job := range loaded {
		m.jobs[job.ID] = job
		m.order = append(m.order, job.ID)
	}
}

func (m *AccountJobManager) persistLocked(job *AccountJob) {
	dir := m.jobsDir()
	if dir == "" || job == nil {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("persist account job %s: %v", job.ID, err)
		return
	}
	data, err := json.MarshalIndent(job, "", "  ")
	if err != nil {
		log.Printf("encode account job %s: %v", job.ID, err)
		return
	}
	tempPath := filepath.Join(dir, job.ID+".json.tmp")
	targetPath := filepath.Join(dir, job.ID+".json")
	if err := os.WriteFile(tempPath, data, 0o600); err != nil {
		log.Printf("write account job %s: %v", job.ID, err)
		return
	}
	if err := os.Rename(tempPath, targetPath); err != nil {
		_ = os.Remove(tempPath)
		log.Printf("replace account job %s: %v", job.ID, err)
	}
}

func randomJobID() string {
	buffer := make([]byte, 8)
	if _, err := rand.Read(buffer); err != nil {
		return "job_" + fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return "job_" + hex.EncodeToString(buffer)
}

func cloneAccountJob(job *AccountJob) AccountJob {
	copied := *job
	copied.Items = make([]AccountJobItem, len(job.Items))
	for i, item := range job.Items {
		copied.Items[i] = item
		if item.User != nil {
			user := *item.User
			copied.Items[i].User = &user
		}
	}
	if job.FinishedAt != nil {
		finished := *job.FinishedAt
		copied.FinishedAt = &finished
	}
	return copied
}

func (m *AccountJobManager) StartRegister(items []AccountJobItem, note string) (AccountJob, error) {
	note = strings.TrimSpace(note)
	cleaned := make([]AccountJobItem, 0, len(items))
	seen := map[string]struct{}{}
	for _, item := range items {
		email := strings.TrimSpace(item.Email)
		if email == "" {
			continue
		}
		lower := strings.ToLower(email)
		if _, exists := seen[lower]; exists {
			continue
		}
		seen[lower] = struct{}{}
		password := strings.TrimSpace(item.Password)
		if password == "" {
			generated, err := generateAccountPassword()
			if err != nil {
				return AccountJob{}, fmt.Errorf("生成随机密码失败: %w", err)
			}
			password = generated
		}
		itemNote := strings.TrimSpace(item.Note)
		if itemNote == "" {
			itemNote = note
		}
		proxy, err := normalizeProxyURL(item.Proxy)
		if err != nil {
			return AccountJob{}, fmt.Errorf("代理地址无效: %w", err)
		}
		cleaned = append(cleaned, AccountJobItem{
			Email: email, Password: password, Name: strings.TrimSpace(item.Name), Note: itemNote, Proxy: proxy, Status: "pending",
		})
	}
	if len(cleaned) == 0 {
		return AccountJob{}, errors.New("请至少提供一个邮箱地址")
	}
	if len(cleaned) > maxAccountJobItems {
		return AccountJob{}, fmt.Errorf("单次最多处理 %d 个账号", maxAccountJobItems)
	}
	run := func(ctx context.Context, item AccountJobItem) (AccountView, error) {
		ctx = withProxyOverride(ctx, item.Proxy)
		return m.service.RegisterAccount(ctx, item.Email, item.Password, item.Name, item.Note)
	}
	return m.startJob("register", cleaned, run)
}

func (m *AccountJobManager) StartImport(items []AccountJobItem) (AccountJob, error) {
	cleaned := make([]AccountJobItem, 0, len(items))
	seen := map[string]struct{}{}
	for _, item := range items {
		email := strings.TrimSpace(item.Email)
		password := strings.TrimSpace(item.Password)
		if email == "" || password == "" {
			continue
		}
		lower := strings.ToLower(email)
		if _, exists := seen[lower]; exists {
			continue
		}
		seen[lower] = struct{}{}
		proxy, err := normalizeProxyURL(item.Proxy)
		if err != nil {
			return AccountJob{}, fmt.Errorf("代理地址无效: %w", err)
		}
		cleaned = append(cleaned, AccountJobItem{
			Email: email, Password: password, Name: strings.TrimSpace(item.Name), Note: strings.TrimSpace(item.Note), Proxy: proxy, Status: "pending",
		})
	}
	if len(cleaned) == 0 {
		return AccountJob{}, errors.New("请至少提供一组有效的邮箱和密码")
	}
	if len(cleaned) > maxAccountJobItems {
		return AccountJob{}, fmt.Errorf("单次最多处理 %d 个账号", maxAccountJobItems)
	}
	run := func(ctx context.Context, item AccountJobItem) (AccountView, error) {
		ctx = withProxyOverride(ctx, item.Proxy)
		return m.service.ImportWithPassword(ctx, item.Email, item.Password, item.Name, item.Note)
	}
	return m.startJob("import_credentials", cleaned, run)
}

func (m *AccountJobManager) startJob(jobType string, items []AccountJobItem, run func(context.Context, AccountJobItem) (AccountView, error)) (AccountJob, error) {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return AccountJob{}, ErrAccountJobRunning
	}
	jobID := randomJobID()
	now := time.Now().UTC()
	job := &AccountJob{
		ID: jobID, Type: jobType, Status: "running", Total: len(items),
		CreatedAt: now, Items: items,
	}
	m.jobs[jobID] = job
	m.order = append(m.order, jobID)
	if len(m.order) > 50 {
		oldest := m.order[0]
		m.order = m.order[1:]
		delete(m.jobs, oldest)
	}
	m.running = true
	m.persistLocked(job)
	snapshot := cloneAccountJob(job)
	m.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
		defer cancel()
		defer func() {
			if recovered := recover(); recovered != nil {
				m.mu.Lock()
				if current, ok := m.jobs[jobID]; ok {
					finished := time.Now().UTC()
					current.FinishedAt = &finished
					current.Status = "failed"
					current.Error = fmt.Sprintf("任务异常终止: %v", recovered)
					m.persistLocked(current)
				}
				m.running = false
				m.mu.Unlock()
			}
		}()
		for i := 0; i < len(items); i++ {
			m.mu.Lock()
			current := m.jobs[jobID]
			item := current.Items[i]
			current.Items[i].Status = "running"
			m.persistLocked(current)
			m.mu.Unlock()

			view, err := run(ctx, item)

			m.mu.Lock()
			current = m.jobs[jobID]
			current.Completed++
			if err != nil {
				current.Failed++
				current.Items[i].Status = "failed"
				current.Items[i].Error = err.Error()
			} else {
				current.Succeeded++
				current.Items[i].Status = "completed"
				current.Items[i].AccountID = view.ID
				current.Items[i].OrgID = view.OrgID
				current.Items[i].Models = len(view.Models)
				current.Items[i].Devices = len(view.Devices)
				if view.User.ID != "" {
					user := view.User
					current.Items[i].User = &user
				}
				if current.Items[i].Name == "" && view.Name != "" {
					current.Items[i].Name = view.Name
				}
			}
			m.persistLocked(current)
			m.mu.Unlock()
		}
		m.mu.Lock()
		current := m.jobs[jobID]
		finished := time.Now().UTC()
		current.FinishedAt = &finished
		switch {
		case current.Failed == 0:
			current.Status = "completed"
		case current.Succeeded == 0:
			current.Status = "failed"
		default:
			current.Status = "partial"
		}
		m.persistLocked(current)
		m.running = false
		m.mu.Unlock()
	}()
	return snapshot, nil
}

func (m *AccountJobManager) Get(id string) (AccountJob, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok {
		return AccountJob{}, false
	}
	return cloneAccountJob(job), true
}

func (m *AccountJobManager) List() []AccountJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	jobs := make([]AccountJob, 0, len(m.order))
	for i := len(m.order) - 1; i >= 0; i-- {
		if job, ok := m.jobs[m.order[i]]; ok {
			jobs = append(jobs, cloneAccountJob(job))
		}
	}
	return jobs
}

func (m *AccountJobManager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}
