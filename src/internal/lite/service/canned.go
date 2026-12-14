package service

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Canned responses (PR8): Lite's canned-responses surface
// (server/routes/canned-responses.ts, server/db/canned-responses-repo.ts)
// over migration 007.
//
// Lite's verified rule (Gowa-Lite @ 0814ff8): canned responses are
// GLOBAL to the team — any logged-in user lists and uses all of them;
// only writes need settings:write, which only the admin role holds.
// There is NO owner-hiding rule in Lite: an agent sees the admin's
// responses. So this service enforces tenancy (spec D16/R-T4 —
// cross-tenant access is ErrNotFound, never a leak) and records the
// author (created_by/created_by_name, Lite Task 3.2/D5), but never
// filters a tenant's list by author.
//
// Permission checks (settings:write on POST/PUT/DELETE) are enforced
// by PR9's RBAC middleware — until then the routes sit behind
// RequireAuth like PR4–PR7, and the inventory's permission column is
// the PR9 enforcement point.
//
// The platform super-admin owns no tenant (spec D15, same rule as
// DeviceService.tenantForWrite): it cannot create tenant-owned rows
// and its list is empty; addressing a tenant's row by id is
// ErrNotFound (fail closed, never reveal another tenant's row).

// CannedService serves Lite canned responses for one tenant.
type CannedService struct {
	st *store.Store
}

// NewCannedService builds the service.
func NewCannedService(st *store.Store) *CannedService {
	return &CannedService{st: st}
}

// --- Lite input validation (validation/schemas.ts) ---

// MaxCannedTitleRunes / MaxCannedBodyRunes are Lite's zod limits:
// title 1..100 chars, body 1..4000 chars (trimmed first).
const (
	MaxCannedTitleRunes = 100
	MaxCannedBodyRunes  = 4000
)

func validateCannedTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", &ValidationError{Msg: "title is required"}
	}
	if utf8.RuneCountInString(title) > MaxCannedTitleRunes {
		return "", &ValidationError{Msg: "title must not exceed 100 characters"}
	}
	return title, nil
}

func validateCannedBody(body string) (string, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return "", &ValidationError{Msg: "body is required"}
	}
	if utf8.RuneCountInString(body) > MaxCannedBodyRunes {
		return "", &ValidationError{Msg: "body must not exceed 4000 characters"}
	}
	return body, nil
}

// tenantForCanned resolves the caller's tenant. The second return
// reports platform scope (super-admin): such a caller owns no canned
// responses.
func (s *CannedService) tenantForCanned(ctx context.Context) (tenantID string, isSuperAdmin bool, err error) {
	return TenantFromSession(ctx)
}

// List returns all of the caller's tenant's canned responses, oldest
// first. A super-admin's list is empty (it owns no tenant).
func (s *CannedService) List(ctx context.Context) ([]*store.CannedResponse, error) {
	tenantID, isSuper, err := s.tenantForCanned(ctx)
	if err != nil {
		return nil, err
	}
	if isSuper {
		return []*store.CannedResponse{}, nil
	}
	return s.st.ListCannedResponses(ctx, store.TenantID(tenantID))
}

// Create inserts a canned response owned by the caller's tenant,
// stamped with the calling user as author.
func (s *CannedService) Create(ctx context.Context, user *store.SessionUser, title, body string) (*store.CannedResponse, error) {
	tenantID, isSuper, err := s.tenantForCanned(ctx)
	if err != nil {
		return nil, err
	}
	if isSuper {
		return nil, &ValidationError{Msg: "the platform super-admin owns no canned responses; manage them as a tenant admin"}
	}
	title, err = validateCannedTitle(title)
	if err != nil {
		return nil, err
	}
	body, err = validateCannedBody(body)
	if err != nil {
		return nil, err
	}
	var createdBy *int64
	createdByName := ""
	if user != nil && user.User != nil {
		createdBy = &user.User.ID
		createdByName = user.User.DisplayName
	}
	return s.st.CreateCannedResponse(ctx, store.TenantID(tenantID), title, body, createdBy, createdByName)
}

// Update applies a partial patch (nil fields keep their value) to one
// of the caller's tenant's responses. No fields → validation error.
// Unknown id or another tenant's row → store.ErrNotFound (404).
func (s *CannedService) Update(ctx context.Context, id int64, title, body *string) (*store.CannedResponse, error) {
	tenantID, isSuper, err := s.tenantForCanned(ctx)
	if err != nil {
		return nil, err
	}
	if isSuper {
		return nil, store.ErrNotFound
	}
	if title == nil && body == nil {
		return nil, &ValidationError{Msg: "nothing to update"}
	}
	current, err := s.st.GetCannedResponse(ctx, store.TenantID(tenantID), id)
	if err != nil {
		return nil, err
	}
	nextTitle, nextBody := current.Title, current.Body
	if title != nil {
		nextTitle, err = validateCannedTitle(*title)
		if err != nil {
			return nil, err
		}
	}
	if body != nil {
		nextBody, err = validateCannedBody(*body)
		if err != nil {
			return nil, err
		}
	}
	return s.st.UpdateCannedResponse(ctx, store.TenantID(tenantID), id, nextTitle, nextBody)
}

// Delete drops one of the caller's tenant's responses. Unknown id or
// another tenant's row → store.ErrNotFound (404).
func (s *CannedService) Delete(ctx context.Context, id int64) error {
	tenantID, isSuper, err := s.tenantForCanned(ctx)
	if err != nil {
		return err
	}
	if isSuper {
		return store.ErrNotFound
	}
	deleted, err := s.st.DeleteCannedResponse(ctx, store.TenantID(tenantID), id)
	if err != nil {
		return err
	}
	if !deleted {
		return store.ErrNotFound
	}
	return nil
}
