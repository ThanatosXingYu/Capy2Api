package app

import (
	"crypto/rand"
	"errors"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"
)

type ModelView struct {
	ID                  string            `json:"id"`
	Alias               string            `json:"alias"`
	Upstream            string            `json:"upstream"`
	Provider            string            `json:"provider"`
	Name                string            `json:"name"`
	ContextWindow       int64             `json:"context_window"`
	OutputLimit         int64             `json:"output_limit"`
	Enabled             bool              `json:"enabled"`
	AccountCount        int               `json:"account_count"`
	Accounts            []string          `json:"accounts"`
	ResponsesChatCompat bool              `json:"responses_chat_compat"`
	Efforts             []string          `json:"efforts,omitempty"`
	DefaultEffort       string            `json:"default_effort,omitempty"`
	Ads                 bool              `json:"ads,omitempty"`
	OptionalAds         bool              `json:"optional_ads,omitempty"`
	Free                bool              `json:"free,omitempty"`
	Unavailable         string            `json:"unavailable,omitempty"`
	Pricing             *CapyModelPricing `json:"pricing,omitempty"`
}

type ModelRoute struct {
	Requested           string
	Upstream            string
	Alias               string
	ResponsesChatCompat bool
	Model               CapyModel
	Account             Account
}

type ModelRouter struct {
	store    *Store
	health   *AccountHealthTracker
	limiter  *RequestLimiter
	mu       sync.Mutex
	next     map[string]int
	bindings map[routeBindingKey]string
}

type routeBindingKey struct {
	APIKeyID string
	Model    string
}

type modelCandidate struct {
	account Account
	model   CapyModel
}

func NewModelRouter(store *Store) *ModelRouter {
	return &ModelRouter{store: store, next: map[string]int{}, bindings: map[routeBindingKey]string{}}
}

func (r *ModelRouter) SetHealthTracker(health *AccountHealthTracker) {
	r.health = health
}

func (r *ModelRouter) SetLimiter(limiter *RequestLimiter) {
	r.limiter = limiter
}

func (r *ModelRouter) Catalog() []ModelView {
	type aggregate struct {
		view        ModelView
		accounts    map[string]struct{}
		available   bool
		unavailable string
	}
	aggregates := map[string]*aggregate{}
	accounts := r.store.Accounts()
	for _, account := range accounts {
		for _, model := range account.Models {
			if strings.TrimSpace(model.ID) == "" {
				continue
			}
			entry := aggregates[model.ID]
			if entry == nil {
				free := capyModelIsFree(model)
				entry = &aggregate{
					view: ModelView{
						ID: model.ID, Alias: model.ID, Upstream: model.ID, Provider: model.Provider, Name: model.Name,
						ContextWindow: model.Limits.Context, OutputLimit: model.Limits.Output,
						Enabled: free, ResponsesChatCompat: defaultResponsesChatCompat(model.ID),
						Efforts: append([]string(nil), model.Efforts...), DefaultEffort: model.DefaultEffort,
						Ads: model.Ads, OptionalAds: model.OptionalAds, Free: free, Pricing: model.Pricing,
					},
					accounts: map[string]struct{}{},
				}
				aggregates[model.ID] = entry
			}
			entry.accounts[account.ID] = struct{}{}
			if capyModelIsFree(model) {
				entry.view.Free = true
				entry.view.Enabled = true
			}
			if model.Unavailable == "" {
				entry.available = true
			} else if entry.unavailable == "" {
				entry.unavailable = model.Unavailable
			}
			if entry.view.Name == "" {
				entry.view.Name = model.Name
			}
			if entry.view.Provider == "" {
				entry.view.Provider = model.Provider
			}
			if entry.view.ContextWindow == 0 {
				entry.view.ContextWindow = model.Limits.Context
			}
			if entry.view.OutputLimit == 0 {
				entry.view.OutputLimit = model.Limits.Output
			}
			if len(entry.view.Efforts) == 0 && len(model.Efforts) > 0 {
				entry.view.Efforts = append([]string(nil), model.Efforts...)
			}
			if entry.view.DefaultEffort == "" {
				entry.view.DefaultEffort = model.DefaultEffort
			}
			if entry.view.Pricing == nil {
				entry.view.Pricing = model.Pricing
			}
		}
	}
	settings := r.store.ModelSettings()
	result := make([]ModelView, 0, len(aggregates))
	for upstream, entry := range aggregates {
		if !entry.available {
			entry.view.Unavailable = entry.unavailable
		}
		entry.view.Enabled = entry.view.Free
		if setting, ok := settings[upstream]; ok {
			entry.view.Alias = setting.Alias
			entry.view.Enabled = setting.Enabled
			entry.view.ResponsesChatCompat = setting.ResponsesChatCompat
		}
		entry.view.Accounts = make([]string, 0, len(entry.accounts))
		for id := range entry.accounts {
			entry.view.Accounts = append(entry.view.Accounts, id)
		}
		sort.Strings(entry.view.Accounts)
		entry.view.AccountCount = len(entry.view.Accounts)
		result = append(result, entry.view)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Free != result[j].Free {
			return result[i].Free
		}
		return result[i].Alias < result[j].Alias
	})
	return result
}

func capyModelIsFree(model CapyModel) bool {
	if model.Ads {
		return true
	}
	return model.Pricing != nil && model.Pricing.Input == 0 && model.Pricing.Output == 0
}

func defaultResponsesChatCompat(string) bool {
	return true
}

func (r *ModelRouter) Resolve(requested string, key APIKey) (ModelRoute, error) {
	return r.ResolveWithStrategy(requested, key, normalizeRouteStrategy(key.RouteStrategy))
}

func (r *ModelRouter) ResolveWithStrategy(requested string, key APIKey, strategy string) (ModelRoute, error) {
	routes, err := r.ResolveCandidatesWithStrategy(requested, key, strategy)
	if err != nil {
		return ModelRoute{}, err
	}
	return routes[0], nil
}

func (r *ModelRouter) ResolveCandidates(requested string, key APIKey) ([]ModelRoute, error) {
	return r.ResolveCandidatesWithStrategy(requested, key, normalizeRouteStrategy(key.RouteStrategy))
}

type noOnlineDeviceError struct {
	Model string
}

func (e *noOnlineDeviceError) Error() string {
	return "no active account with an online device is available for this model"
}

func (r *ModelRouter) candidateAccounts(selected *ModelView, requireOnlineDevice bool) []modelCandidate {
	var candidates []modelCandidate
	for _, accountView := range r.store.Accounts() {
		if !accountView.Enabled || accountView.Status != "active" || strings.TrimSpace(accountView.OrgID) == "" {
			continue
		}
		if accountView.CooldownUntil != nil && accountView.CooldownUntil.After(time.Now()) {
			continue
		}
		if r.health != nil && !r.health.Allow(accountView.ID) {
			continue
		}
		if requireOnlineDevice && !accountHasConnectedDevice(accountView) {
			continue
		}
		account, _, _, err := r.store.Account(accountView.ID)
		if err != nil {
			continue
		}
		for _, model := range account.Models {
			if model.ID == selected.Upstream && model.Unavailable == "" {
				candidates = append(candidates, modelCandidate{account: account, model: model})
				break
			}
		}
	}
	return candidates
}

func (r *ModelRouter) ResolveCandidatesWithStrategy(requested string, key APIKey, strategy string) ([]ModelRoute, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return nil, errors.New("model is required")
	}
	var selected *ModelView
	for _, model := range r.Catalog() {
		if model.Enabled && (model.Alias == requested || model.Upstream == requested) {
			copy := model
			selected = &copy
			break
		}
	}
	if selected == nil {
		return nil, errors.New("model is not available")
	}
	if len(key.AllowedModels) > 0 && !containsString(key.AllowedModels, requested) && !containsString(key.AllowedModels, selected.Upstream) && !containsString(key.AllowedModels, selected.Alias) {
		return nil, errors.New("API key is not allowed to use this model")
	}
	candidates := r.candidateAccounts(selected, true)
	if len(candidates) == 0 {
		if len(r.candidateAccounts(selected, false)) > 0 {
			return nil, &noOnlineDeviceError{Model: selected.Upstream}
		}
		return nil, errors.New("no active account is available for this model")
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		ci, si, li, ai := r.candidateMetrics(candidates[i])
		cj, sj, lj, aj := r.candidateMetrics(candidates[j])
		if ci != cj {
			return ci < cj
		}
		if si != sj {
			return si > sj
		}
		if li != lj {
			return li < lj
		}
		if ai != aj {
			return ai < aj
		}
		return false
	})
	strategy = normalizeRouteStrategy(strategy)
	index := 0
	persistBinding := false
	if strategy == RouteStrategyFill {
		bindingKey := routeBindingKey{APIKeyID: key.ID, Model: selected.Upstream}
		assignments := r.store.APIKeyRouteAssignments(selected.Upstream)
		r.mu.Lock()
		boundAccountID := r.bindings[bindingKey]
		if boundAccountID == "" && key.RouteBindings != nil {
			boundAccountID = key.RouteBindings[selected.Upstream].AccountID
		}
		for candidateIndex, candidate := range candidates {
			if candidate.account.ID == boundAccountID {
				index = candidateIndex
				break
			}
		}
		if boundAccountID == "" || candidates[index].account.ID != boundAccountID {
			for binding, accountID := range r.bindings {
				if binding.Model == selected.Upstream {
					assignments[binding.APIKeyID] = accountID
				}
			}
			delete(assignments, key.ID)
			index = leastUsedCandidateIndex(candidates, assignments, r.next[selected.Upstream])
			r.next[selected.Upstream]++
			persistBinding = true
		}
		r.bindings[bindingKey] = candidates[index].account.ID
		r.mu.Unlock()
		if persistBinding && key.ID != "" {
			_ = r.store.SetAPIKeyRouteBinding(key.ID, selected.Upstream, candidates[index].account.ID)
		}
	} else {
		index = r.pickCandidateIndex(candidates, selected.Upstream)
	}
	order := make([]int, 0, len(candidates))
	order = append(order, index)
	for candidateIndex := range candidates {
		if candidateIndex != index {
			order = append(order, candidateIndex)
		}
	}
	routes := make([]ModelRoute, 0, len(order))
	for _, candidateIndex := range order {
		choice := candidates[candidateIndex]
		routes = append(routes, ModelRoute{
			Requested: requested, Upstream: selected.Upstream, Alias: selected.Alias,
			ResponsesChatCompat: selected.ResponsesChatCompat,
			Model:               choice.model, Account: choice.account,
		})
	}
	return routes, nil
}

func (r *ModelRouter) candidateMetrics(candidate modelCandidate) (consecutive int, successRate float64, loadRatio float64, avgLatency float64) {
	consecutive = candidate.account.ConsecutiveErr
	successRate = 1
	if r.health != nil {
		snapshot := r.health.AccountSnapshot(candidate.account.ID)
		if snapshot.ConsecutiveFailures > consecutive {
			consecutive = snapshot.ConsecutiveFailures
		}
		if snapshot.Success > 0 || snapshot.Failure > 0 {
			successRate = snapshot.SuccessRate
		}
		avgLatency = snapshot.AvgLatencyMS
	}
	active, limit := 0, maxConcurrentPerAccount
	if r.limiter != nil {
		active = r.limiter.AccountActive(candidate.account.ID)
		limit = r.limiter.AccountLimit(candidate.account.ID)
	}
	if limit <= 0 {
		limit = 1
	}
	loadRatio = float64(active) / float64(limit)
	return
}

func (r *ModelRouter) pickCandidateIndex(candidates []modelCandidate, upstream string) int {
	if len(candidates) <= 1 {
		return 0
	}
	bestConsecutive, bestSuccess, bestLoad, bestLatency := r.candidateMetrics(candidates[0])
	end := 1
	for end < len(candidates) {
		consecutive, success, load, latency := r.candidateMetrics(candidates[end])
		if consecutive != bestConsecutive || success != bestSuccess || load != bestLoad || latency != bestLatency {
			break
		}
		end++
	}
	if end <= 1 {
		return 0
	}
	r.mu.Lock()
	offset := r.next[upstream]
	r.next[upstream] = offset + 1
	r.mu.Unlock()
	return offset % end
}

func (r *ModelRouter) RememberAPIKeyRoute(keyID, model, accountID string) {
	keyID = strings.TrimSpace(keyID)
	model = strings.TrimSpace(model)
	accountID = strings.TrimSpace(accountID)
	if keyID == "" || model == "" || accountID == "" {
		return
	}
	r.mu.Lock()
	r.bindings[routeBindingKey{APIKeyID: keyID, Model: model}] = accountID
	r.mu.Unlock()
	_ = r.store.SetAPIKeyRouteBinding(keyID, model, accountID)
}

func leastUsedCandidateIndex(candidates []modelCandidate, assignments map[string]string, offset int) int {
	counts := make(map[string]int, len(candidates))
	for _, accountID := range assignments {
		counts[accountID]++
	}
	minimum := -1
	indices := make([]int, 0, len(candidates))
	for index, candidate := range candidates {
		count := counts[candidate.account.ID]
		if minimum == -1 || count < minimum {
			minimum = count
			indices = indices[:0]
			indices = append(indices, index)
			continue
		}
		if count == minimum {
			indices = append(indices, index)
		}
	}
	return indices[offset%len(indices)]
}

func randomCandidateIndex(size int) int {
	if size <= 1 {
		return 0
	}
	value, err := rand.Int(rand.Reader, big.NewInt(int64(size)))
	if err != nil {
		return int(time.Now().UnixNano() % int64(size))
	}
	return int(value.Int64())
}

func (r *ModelRouter) ForgetAPIKeyRoutes(keyID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for binding := range r.bindings {
		if binding.APIKeyID == keyID {
			delete(r.bindings, binding)
		}
	}
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
