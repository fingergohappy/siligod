package provider

import (
	"sync"

	"github.com/fingergohappy/siligod/internal/protocol"
)

// Registry holds all active AgentProvider implementations.
type Registry struct {
	mu        sync.RWMutex
	order     []protocol.ProviderID
	providers map[protocol.ProviderID]AgentProvider
}

// NewRegistry creates an empty provider registry.
func NewRegistry() *Registry {
	return &Registry{
		providers: make(map[protocol.ProviderID]AgentProvider),
	}
}

// Register adds or replaces a provider in the registry.
func (r *Registry) Register(p AgentProvider) {
	if p == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	id := p.ID()
	if _, exists := r.providers[id]; !exists {
		r.order = append(r.order, id)
	}
	r.providers[id] = p
}

// Get returns the provider for id, or nil if unregistered.
func (r *Registry) Get(id protocol.ProviderID) AgentProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.providers[id]
}

// All returns all registered providers in registration order.
func (r *Registry) All() []AgentProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]AgentProvider, 0, len(r.order))
	for _, id := range r.order {
		if p, ok := r.providers[id]; ok {
			out = append(out, p)
		}
	}
	return out
}

// DetectPane evaluates every registered provider against ctx and returns the highest-confidence hit.
func (r *Registry) DetectPane(ctx DetectContext) *DetectResult {
	var best *DetectResult
	for _, p := range r.All() {
		hit := p.Detect(ctx)
		if hit != nil && (best == nil || hit.Confidence > best.Confidence) {
			best = hit
		}
	}
	return best
}
