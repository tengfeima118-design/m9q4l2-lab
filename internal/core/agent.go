package core

import "fmt"

// 功能装配槽位名。
type CapName string

const (
	CapLogin   CapName = "login"
	CapCheckin CapName = "checkin"
	CapBalance CapName = "balance"
	CapModels  CapName = "models"
	CapRelay   CapName = "relay"
)

// Agent 是一个 capability 容器（功能可装入、可替换、数量可变）。
type Agent struct {
	ID          string
	Name        string
	ModelPrefix string
	Meta        map[string]string
	caps        map[CapName]any
}

func NewAgent(id, name string) *Agent {
	return &Agent{ID: id, Name: name, Meta: map[string]string{}, caps: map[CapName]any{}}
}

func (a *Agent) SetMeta(k, v string) { a.Meta[k] = v }

func (a *Agent) Use(c CapName, impl any) *Agent {
	a.caps[c] = impl
	return a
}

func (a *Agent) Get(c CapName) (any, bool) {
	v, ok := a.caps[c]
	return v, ok
}

func (a *Agent) Has(c CapName) bool { _, ok := a.caps[c]; return ok }

func (a *Agent) CapNames() []string {
	out := make([]string, 0, len(a.caps))
	for _, c := range []CapName{CapLogin, CapCheckin, CapBalance, CapModels, CapRelay} {
		if _, ok := a.caps[c]; ok {
			out = append(out, string(c))
		}
	}
	return out
}

// 类型安全取用。
func (a *Agent) Loginner() (Loginner, bool) {
	v, ok := a.caps[CapLogin]
	if !ok {
		return nil, false
	}
	x, ok := v.(Loginner)
	return x, ok
}

func (a *Agent) Checkiner() (Checkiner, bool) {
	v, ok := a.caps[CapCheckin]
	if !ok {
		return nil, false
	}
	x, ok := v.(Checkiner)
	return x, ok
}

func (a *Agent) Balancer() (Balancer, bool) {
	v, ok := a.caps[CapBalance]
	if !ok {
		return nil, false
	}
	x, ok := v.(Balancer)
	return x, ok
}

func (a *Agent) ModelLister() (ModelLister, bool) {
	v, ok := a.caps[CapModels]
	if !ok {
		return nil, false
	}
	x, ok := v.(ModelLister)
	return x, ok
}

func (a *Agent) Relayer() (Relayer, bool) {
	v, ok := a.caps[CapRelay]
	if !ok {
		return nil, false
	}
	x, ok := v.(Relayer)
	return x, ok
}

// Registry 注册表。
type Registry struct {
	byID  map[string]*Agent
	order []string
}

func NewRegistry() *Registry { return &Registry{byID: map[string]*Agent{}} }

func (r *Registry) Register(a *Agent) {
	if _, ok := r.byID[a.ID]; !ok {
		r.order = append(r.order, a.ID)
	}
	r.byID[a.ID] = a
}

func (r *Registry) Get(id string) (*Agent, bool) { a, ok := r.byID[id]; return a, ok }

func (r *Registry) All() []*Agent {
	out := make([]*Agent, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.byID[id])
	}
	return out
}

func (r *Registry) FindByPrefix(model string) (*Agent, string, error) {
	// 模型前缀形如 "trae:xxx"。
	for _, id := range r.order {
		a := r.byID[id]
		p := a.ModelPrefix
		if p == "" {
			p = a.ID + ":"
		}
		if len(model) > len(p) && model[:len(p)] == p {
			return a, model[len(p):], nil
		}
	}
	return nil, "", fmt.Errorf("unknown model prefix: %s", model)
}
