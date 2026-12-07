package webapi

import (
	"net/http"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// Infrastructure billing (docs/USER_GUIDE.md §9.1).

func (s *Server) billingRoutes() {
	s.handle("GET /api/billing", s.billing)
	s.handle("POST /api/providers", s.saveProvider)
	s.handle("PUT /api/providers/{id}", s.saveProvider)
	s.handle("DELETE /api/providers/{id}", s.deleteProvider)
	s.handle("PATCH /api/nodes/{id}/billing", s.nodeBilling)
	s.handle("POST /api/billing/expenses", s.saveExpense)
	s.handle("PUT /api/billing/expenses/{id}", s.saveExpense)
	s.handle("DELETE /api/billing/expenses/{id}", s.deleteExpense)
}

// Provider is a hosting provider as the UI sees it.
type Provider struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	LoginURL string `json:"loginUrl"`
	Icon     string `json:"icon"`
}

func providerDTO(p *store.Provider) Provider {
	return Provider{ID: p.ID, Name: p.Name, URL: p.URL, LoginURL: p.LoginURL, Icon: p.Icon}
}

type expenseDTO struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	ProviderID  *int64  `json:"providerId"`
	Cost        float64 `json:"cost"`
	Currency    string  `json:"currency"`
	CostPeriod  string  `json:"costPeriod"`
	CostEvery   int     `json:"costEvery"`
	MonthlyCost float64 `json:"monthlyCost"`
	PaidUntil   *int64  `json:"paidUntil"`
	Note        string  `json:"note"`
}

func toExpenseDTO(eb service.ExpenseBill) expenseDTO {
	e := eb.Expense
	return expenseDTO{
		ID:          e.ID,
		Name:        e.Name,
		ProviderID:  e.ProviderID,
		Cost:        e.Cost,
		Currency:    e.Currency,
		CostPeriod:  e.CostPeriod,
		CostEvery:   e.CostEvery,
		MonthlyCost: eb.MonthlyCost,
		PaidUntil:   e.PaidUntil,
		Note:        e.Note,
	}
}

// billing serves the «Биллинг» page: GET /api/billing.
func (s *Server) billing(r *http.Request) (any, error) {
	ctx := r.Context()
	ps, err := s.svc.Providers(ctx)
	if err != nil {
		return nil, err
	}
	providers := make([]Provider, 0, len(ps))
	for _, p := range ps {
		providers = append(providers, providerDTO(p))
	}
	bills, err := s.svc.BillingOverview(ctx)
	if err != nil {
		return nil, err
	}
	nodes := make([]map[string]any, 0, len(bills))
	for _, nb := range bills {
		n, b := nb.Node, nb.Billing
		nodes = append(nodes, map[string]any{
			"id": n.ID, "code": n.Code, "name": n.Name, "flag": xrayconf.CountryFlag(n.Country), "enabled": n.Enabled,
			"providerId": b.ProviderID, "cost": b.Cost, "currency": b.Currency, "costPeriod": b.CostPeriod, "costEvery": b.CostEvery,
			"monthlyCost": nb.MonthlyCost, "paidUntil": b.PaidUntil, "trafficLimit": b.TrafficLimit, "resetDay": b.ResetDay,
			"trafficCount": b.TrafficCount, "used": nb.Used, "periodFrom": nb.PeriodFrom, "periodTo": nb.PeriodTo,
			"offByLimit": nb.OffByLimit, "overridden": b.OverridePeriod == nb.PeriodFrom && b.OverridePeriod != 0,
		})
	}
	ebills, err := s.svc.ExpensesOverview(ctx)
	if err != nil {
		return nil, err
	}
	expenses := make([]expenseDTO, 0, len(ebills))
	for _, eb := range ebills {
		expenses = append(expenses, toExpenseDTO(eb))
	}
	return map[string]any{
		"providers":  providers,
		"nodes":      nodes,
		"expenses":   expenses,
		"margin":     service.LimitMargin,
		"remindDays": int(service.PayReminder.Hours() / 24),
	}, nil
}

type providerReq struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	LoginURL string `json:"loginUrl"`
	Refresh  bool   `json:"refresh"` // fetch the name and the icon from the site again
}

// saveProvider creates (POST /api/providers) or edits (PUT /api/providers/{id}) a provider.
func (s *Server) saveProvider(r *http.Request) (any, error) {
	var req providerReq
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	in := service.ProviderInput{Name: req.Name, URL: req.URL, LoginURL: req.LoginURL}
	var p *store.Provider
	var err error
	if r.PathValue("id") == "" {
		p, err = s.svc.CreateProvider(r.Context(), actor(r), in)
	} else {
		id, perr := pathID(r, "id")
		if perr != nil {
			return nil, perr
		}
		p, err = s.svc.UpdateProvider(r.Context(), actor(r), id, in, req.Refresh)
	}
	if err != nil {
		return nil, err
	}
	return providerDTO(p), nil
}

func (s *Server) deleteProvider(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.svc.DeleteProvider(r.Context(), actor(r), id)
}

type billingReq struct {
	ProviderID   *int64   `json:"providerId"`
	Cost         *float64 `json:"cost"`
	Currency     *string  `json:"currency"`
	CostPeriod   *string  `json:"costPeriod"`
	CostEvery    *int     `json:"costEvery"`
	PaidUntil    *int64   `json:"paidUntil"`
	TrafficLimit *int64   `json:"trafficLimit"`
	ResetDay     *int     `json:"resetDay"`
	TrafficCount *string  `json:"trafficCount"`
}

// nodeBilling changes a node's provider, cost or traffic limit: PATCH /api/nodes/{id}/billing.
func (s *Server) nodeBilling(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var req billingReq
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	_, err = s.svc.SetNodeBilling(r.Context(), actor(r), id, service.NodeBillingInput{ProviderID: req.ProviderID, Cost: req.Cost,
		Currency: req.Currency, CostPeriod: req.CostPeriod, CostEvery: req.CostEvery, PaidUntil: req.PaidUntil, TrafficLimit: req.TrafficLimit,
		ResetDay: req.ResetDay, TrafficCount: req.TrafficCount})
	return nil, err
}

type expenseReq struct {
	Name       string  `json:"name"`
	ProviderID int64   `json:"providerId"`
	Cost       float64 `json:"cost"`
	Currency   string  `json:"currency"`
	CostPeriod string  `json:"costPeriod"`
	CostEvery  int     `json:"costEvery"`
	PaidUntil  int64   `json:"paidUntil"`
	Note       string  `json:"note"`
}

// saveExpense creates (POST /api/billing/expenses) or edits (PUT /api/billing/expenses/{id}) a custom expense.
func (s *Server) saveExpense(r *http.Request) (any, error) {
	var req expenseReq
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	in := service.ExpenseInput{
		Name:       req.Name,
		ProviderID: req.ProviderID,
		Cost:       req.Cost,
		Currency:   req.Currency,
		CostPeriod: req.CostPeriod,
		CostEvery:  req.CostEvery,
		PaidUntil:  req.PaidUntil,
		Note:       req.Note,
	}
	var e *store.BillingExpense
	var err error
	if r.PathValue("id") == "" {
		e, err = s.svc.CreateExpense(r.Context(), actor(r), in)
	} else {
		id, perr := pathID(r, "id")
		if perr != nil {
			return nil, perr
		}
		e, err = s.svc.UpdateExpense(r.Context(), actor(r), id, in)
	}
	if err != nil {
		return nil, err
	}
	return toExpenseDTO(service.ExpenseBill{
		Expense:     e,
		MonthlyCost: service.MonthlyCost(e.Cost, e.CostEvery, e.CostPeriod),
	}), nil
}

func (s *Server) deleteExpense(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.svc.DeleteExpense(r.Context(), actor(r), id)
}
