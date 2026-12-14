package store

// TenantID is the typed tenant scope for store methods (expert-review
// F-15: isolation by convention, not by structure). A plain string
// tenant parameter is indistinguishable from a device id, connection
// id or chat JID at a call site, so swapping two string arguments
// compiles clean and silently scopes a query to the wrong tenant.
// TenantID makes that swap a compile error wherever it is adopted.
//
// Adoption is incremental, one boundary per PR (F-15 plan in
// HANDOFF.md): canned responses are the first migrated boundary.
// The remaining tenantID string parameters migrate file by file at
// touch time; tenant_guard_test.go fails CI for any NEW exported
// store method that takes no tenant scope at all, so the untyped
// surface can only shrink.
type TenantID string

// String returns the raw tenant id (SQL arguments, logs, JSON).
func (t TenantID) String() string { return string(t) }

// IsZero reports whether no tenant is set. The zero value is never a
// valid tenant scope for a tenant-owned table — callers resolve the
// tenant from the session first (super-admin platform scope is a
// separate, explicit path, never an empty TenantID passed down).
func (t TenantID) IsZero() bool { return t == "" }
