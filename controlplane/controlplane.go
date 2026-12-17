// Package controlplane provides the minimal Enterprise Control Plane slice
// shared by the journal and the kernel API: static bearer tokens resolved
// from environment configuration, a small role ladder and project scoping.
//
// Tokens are configured as ;-separated entries
//
//	<token>:<subject>:<role>:<projects>[:<grants>]
//
// where role is one of reader, writer, operator, admin, projects is "*"
// or a comma-separated project list and grants is an optional comma-separated
// list of explicit permission grants (e.g. "View Sensitive Output") beyond
// the role set. When no tokens are configured the gate
// is disabled and every request passes as an anonymous admin — this keeps
// local development and existing fixtures working. Deployment for a team is
// expected to always configure tokens.
package controlplane

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
)

// Role is the permission ladder. Higher roles include all lower rights.
type Role int

const (
	RoleNone Role = iota
	RoleReader
	RoleWriter
	RoleOperator
	RoleAdmin
)

func ParseRole(raw string) (Role, error) {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "reader", "viewer": // viewer is the workspace Users-page alias for reader
		return RoleReader, nil
	case "writer":
		return RoleWriter, nil
	case "operator":
		return RoleOperator, nil
	case "admin":
		return RoleAdmin, nil
	default:
		return RoleNone, fmt.Errorf("unknown role %q (want reader, writer, operator or admin)", raw)
	}
}

func (r Role) String() string {
	switch r {
	case RoleReader:
		return "reader"
	case RoleWriter:
		return "writer"
	case RoleOperator:
		return "operator"
	case RoleAdmin:
		return "admin"
	default:
		return "none"
	}
}

// Principal is one authenticated identity.
type Principal struct {
	Subject  string
	Role     Role
	Projects []string // contains "*" when the token spans all projects
	// UserID links the principal to its workspace_user record when the token
	// belongs to a database user. Empty for static environment tokens.
	UserID string
	// OrgUnitID is the user's org unit (docs/org-structure.md §3.3); empty for
	// unassigned users and service tokens.
	OrgUnitID string
	// VisibleUnits is the user's ancestor chain (self included) used to filter
	// org-bound resources. nil disables filtering: admins, unassigned users,
	// and service tokens (the runtime must not depend on one person's rights).
	VisibleUnits []string
	// OrgRoles are roles granted on org units (docs/org-structure.md §13):
	// each acts on its unit and subtree, upgrading the installation role
	// inside that scope. Empty for static tokens.
	OrgRoles []OrgRoleGrant
	// Grants are explicit permission grants beyond the role set (granular
	// authorization §5.1): a permission that no role carries by default — most
	// notably "View Sensitive Output" — is only ever added here, never implied
	// by a role. Static tokens carry grants in the optional fifth entry field
	// `token:subject:role:projects:grants` (comma-separated); token/DB/session
	// principals may set the field directly. Empty for principals built before
	// this field existed.
	Grants []string
}

// HasGrant reports whether the principal holds the named explicit grant.
func (p Principal) HasGrant(name string) bool {
	name = strings.TrimSpace(name)
	for _, grant := range p.Grants {
		if strings.EqualFold(strings.TrimSpace(grant), name) {
			return true
		}
	}
	return false
}

// OrgRoleGrant is one role granted on an org unit. Path is the unit's self
// path (ancestor ids plus the unit id, dot-separated) so subtree checks
// resolve without touching the tree.
type OrgRoleGrant struct {
	UnitID string
	Path   string
	Role   Role
}

// MaxRoleAt returns the effective role the principal holds at a resource
// bound to unitID: the installation role, or the strongest grant whose unit
// is the resource unit or one of its ancestors. unitPath is the bound unit's
// ancestor path (its Path column). Global resources (empty unit) answer the
// installation role alone — a subtree grant never leaks to globals.
func (p Principal) MaxRoleAt(unitID, unitPath string) Role {
	best := p.Role
	for _, g := range p.OrgRoles {
		if g.Role <= best || g.Path == "" {
			continue
		}
		if g.UnitID == unitID || unitPath == g.Path || strings.HasPrefix(unitPath, g.Path+".") {
			best = g.Role
		}
	}
	return best
}

// AllowsProject reports whether the principal may touch the project. The
// empty project (unscoped operational endpoints) is always allowed.
func (p Principal) AllowsProject(project string) bool {
	if project == "" {
		return true
	}
	for _, allowed := range p.Projects {
		if allowed == "*" || allowed == project {
			return true
		}
	}
	return false
}

func (p Principal) AllowsAllProjects() bool {
	for _, allowed := range p.Projects {
		if allowed == "*" {
			return true
		}
	}
	return false
}

// AllowedProjects returns the project set a cross-project listing may show
// (docs/activity-scoping.md §5). all=true means the principal spans every
// project and the caller needs no constraint. all=false with a non-empty
// list is the any-of filter; all=false with an empty list means the principal
// sees no projects at all — the caller must answer with an empty result, not
// an unfiltered one (an empty ANY-list in SQL matches nothing, but a skipped
// filter would leak everything).
func (p Principal) AllowedProjects() (projects []string, all bool) {
	if p.AllowsAllProjects() {
		return nil, true
	}
	for _, allowed := range p.Projects {
		if allowed != "" && allowed != "*" {
			projects = append(projects, allowed)
		}
	}
	return projects, false
}

// Gate resolves bearer tokens to principals. A nil *Gate (or one created
// from an empty token list) is disabled and authorizes everything.
//
// Static tokens from the environment live in byToken (immutable after
// startup). Tokens of workspace users live in the database and can change
// at runtime, so they are kept in a separate reloadable set guarded by a
// mutex. The internal token is the kernel's loopback self-access credential
// (agent tools calling the workspace API): it is accepted while the gate is
// enabled but never enables the gate by itself, so a fresh installation can
// bootstrap through the anonymous admin until the first user exists.
type Gate struct {
	byToken        map[string]Principal
	internalToken  string
	dbMu           sync.RWMutex
	dbByToken      map[string]Principal
	sessionMu      sync.RWMutex
	sessionResolve SessionResolver
}

// SessionCookie is the browser session cookie name (docs/auth-federation.md
// §5.2): httpOnly, the value is the random auth_session id.
const SessionCookie = "tm_session"

// SessionResolver resolves a session id to its principal. The workspace layer
// owns expiry checks and sliding renewal; the gate only consumes the verdict
// so controlplane stays free of storage concerns.
type SessionResolver func(ctx context.Context, sessionID string) (Principal, bool)

// SetSessionResolver installs the resolver used for cookie-authenticated
// requests. Without one (nil gate or never wired) cookies simply never
// authenticate — bearer tokens remain the only path.
func (g *Gate) SetSessionResolver(resolve SessionResolver) {
	if g == nil {
		return
	}
	g.sessionMu.Lock()
	g.sessionResolve = resolve
	g.sessionMu.Unlock()
}

func (g *Gate) sessionPrincipal(ctx context.Context, sessionID string) (Principal, bool) {
	g.sessionMu.RLock()
	resolve := g.sessionResolve
	g.sessionMu.RUnlock()
	if resolve == nil {
		return Principal{}, false
	}
	return resolve(ctx, sessionID)
}

// SetInternalToken installs the loopback self-access token. It is only
// meaningful on a gate that may become enabled later (see Enabled); setting
// it on a nil gate is a no-op like every other mutation.
func (g *Gate) SetInternalToken(token string) {
	if g == nil {
		return
	}
	g.internalToken = strings.TrimSpace(token)
}

// InternalToken returns the loopback self-access token installed by
// SetInternalToken (empty when none) — callers refresh it periodically and
// skip the write when it did not change.
func (g *Gate) InternalToken() string {
	if g == nil {
		return ""
	}
	return g.internalToken
}

// NewGate parses the token configuration. An empty raw value yields a
// disabled gate and no error.
func NewGate(raw string) (*Gate, error) {
	entries := strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == '\n' })
	if len(entries) == 0 {
		return nil, nil
	}
	gate := &Gate{byToken: make(map[string]Principal, len(entries))}
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		// Five fields at most: the fifth (optional) field carries explicit
		// permission grants, comma-separated — `token:subject:role:projects:grants`.
		parts := strings.SplitN(entry, ":", 5)
		if len(parts) < 4 {
			return nil, fmt.Errorf("auth token entry must be token:subject:role:projects[:grants], got %q", entry)
		}
		token := strings.TrimSpace(parts[0])
		subject := strings.TrimSpace(parts[1])
		role, err := ParseRole(parts[2])
		if err != nil {
			return nil, err
		}
		if token == "" || subject == "" {
			return nil, fmt.Errorf("auth token entry needs a token and a subject, got %q", entry)
		}
		projects := []string{}
		for _, project := range strings.Split(parts[3], ",") {
			if project = strings.TrimSpace(project); project != "" {
				projects = append(projects, project)
			}
		}
		if len(projects) == 0 {
			return nil, fmt.Errorf("auth token entry needs at least one project (or *), got %q", entry)
		}
		var grants []string
		if len(parts) == 5 {
			for _, grant := range strings.Split(parts[4], ",") {
				if grant = strings.TrimSpace(grant); grant != "" {
					grants = append(grants, grant)
				}
			}
		}
		gate.byToken[token] = Principal{Subject: subject, Role: role, Projects: projects, Grants: grants}
	}
	if len(gate.byToken) == 0 {
		return nil, nil
	}
	return gate, nil
}

// Enabled reports whether authentication is active. Static environment
// tokens or live workspace-user tokens both count: creating the first
// workspace user on a tokenless installation locks the anonymous admin out
// without a restart. The internal loopback token deliberately does not count
// — it must never turn authentication on by itself.
func (g *Gate) Enabled() bool {
	return g != nil && (len(g.byToken) > 0 || g.DBTokenCount() > 0)
}

// TokenCount is the number of configured tokens (for startup logs).
func (g *Gate) TokenCount() int {
	if g == nil {
		return 0
	}
	return len(g.byToken) + g.DBTokenCount()
}

// SetDBTokens atomically replaces the set of workspace-user tokens. The
// static environment tokens are never affected. A nil gate is disabled
// and ignores the call.
func (g *Gate) SetDBTokens(principals map[string]Principal) {
	if g == nil {
		return
	}
	tokens := make(map[string]Principal, len(principals))
	for token, p := range principals {
		if token = strings.TrimSpace(token); token != "" {
			tokens[token] = p
		}
	}
	g.dbMu.Lock()
	g.dbByToken = tokens
	g.dbMu.Unlock()
}

// DBTokenCount returns the number of live workspace-user tokens.
func (g *Gate) DBTokenCount() int {
	if g == nil {
		return 0
	}
	g.dbMu.RLock()
	defer g.dbMu.RUnlock()
	return len(g.dbByToken)
}

func (g *Gate) dbPrincipal(token string) (Principal, bool) {
	g.dbMu.RLock()
	defer g.dbMu.RUnlock()
	p, ok := g.dbByToken[token]
	return p, ok
}

func (g *Gate) dbTokensSnapshot() map[string]Principal {
	g.dbMu.RLock()
	defer g.dbMu.RUnlock()
	snapshot := make(map[string]Principal, len(g.dbByToken))
	for token, p := range g.dbByToken {
		snapshot[token] = p
	}
	return snapshot
}

type contextKey struct{}

// Authenticate is HTTP middleware. When the gate is enabled it requires a
// valid bearer token on every request except health checks, and stores the
// principal in the request context. A disabled gate passes everything
// through with an anonymous admin principal.
func (g *Gate) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.Enabled() {
			// A disabled gate is anonymous admin for humans — but the kernel's
			// loopback self-access keeps its identity even here: identity-sensitive
			// boundaries (plaintext provider credentials, human-only reviews) key
			// off the principal, and a fresh install's kernel runs model calls
			// before the first user exists. The internal token still never enables
			// the gate — it only pins identity when presented.
			if token, ok := BearerToken(r); ok && g.internalToken != "" && token == g.internalToken {
				principal := Principal{Subject: "kernel-internal", Role: RoleOperator, Projects: []string{"*"}}
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), contextKey{}, principal)))
				return
			}
			anonymous := Principal{Subject: "anonymous", Role: RoleAdmin, Projects: []string{"*"}}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), contextKey{}, anonymous)))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/healthz") {
			next.ServeHTTP(w, r)
			return
		}
		token, _ := BearerToken(r)
		principal, known := g.byToken[token]
		if !known {
			principal, known = g.dbPrincipal(token)
		}
		if !known && token != "" && g.internalToken != "" && token == g.internalToken {
			principal, known = Principal{Subject: "kernel-internal", Role: RoleOperator, Projects: []string{"*"}}, true
		}
		// Browser sessions: no bearer at all (or an unknown one) falls through to
		// the session cookie — the SPA authenticates this way after the OIDC
		// callback (docs/auth-federation.md §5.2-§5.3). A present-but-invalid
		// cookie is indistinguishable from no cookie: same 401.
		if !known {
			if cookie, cErr := r.Cookie(SessionCookie); cErr == nil && cookie.Value != "" {
				principal, known = g.sessionPrincipal(r.Context(), cookie.Value)
			}
		}
		// ok from BearerToken is irrelevant here: a header that doesn't parse
		// yields an empty token, which never resolves — so "known" alone decides.
		// A cookie session resolves without any header at all (browser SPA).
		if !known {
			writeError(w, http.StatusUnauthorized, "a valid bearer token is required")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), contextKey{}, principal)))
	})
}

// BearerToken extracts the bearer token from the request.
func BearerToken(r *http.Request) (string, bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header != "" {
		if token, ok := strings.CutPrefix(header, "Bearer "); ok {
			return strings.TrimSpace(token), true
		}
		// Integrations that can only speak HTTP Basic (Azure DevOps service
		// hooks and friends) carry the token as the password; the username is
		// ignored. The credential is the same workspace token, only the
		// transport encoding differs.
		if encoded, ok := strings.CutPrefix(header, "Basic "); ok {
			if decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded)); err == nil {
				if _, password, found := strings.Cut(string(decoded), ":"); found && strings.TrimSpace(password) != "" {
					return strings.TrimSpace(password), true
				}
			}
		}
	}
	// Also accept ?token= query parameter for SSE / EventSource connections
	// which cannot set custom headers.
	if token := strings.TrimSpace(r.URL.Query().Get("token")); token != "" {
		return token, true
	}
	return "", false
}

// Allow authorizes the request for at least min role over every listed
// project. It writes the 401/403 response itself and returns false when the
// handler must stop. A request that was not authenticated can only mean the
// gate is disabled (the middleware injects an anonymous principal when it
// is), so it is allowed.
func (g *Gate) Allow(w http.ResponseWriter, r *http.Request, min Role, projects ...string) bool {
	principal, authenticated := r.Context().Value(contextKey{}).(Principal)
	if !authenticated {
		if g.Enabled() {
			// Enabled gate but no principal: the handler was mounted without
			// the Authenticate middleware. Fail closed.
			writeError(w, http.StatusUnauthorized, "a valid bearer token is required")
			return false
		}
		return true
	}
	if !g.Enabled() {
		return true
	}
	for _, project := range projects {
		// An unfiltered cross-project query is only valid for tokens that
		// explicitly span all projects.
		if project == "" {
			if !principal.AllowsAllProjects() {
				writeError(w, http.StatusForbidden, fmt.Sprintf("token %q may not query across projects; set a project filter", principal.Subject))
				return false
			}
			continue
		}
		if !principal.AllowsProject(project) {
			writeError(w, http.StatusForbidden, fmt.Sprintf("token %q has no access to project %q", principal.Subject, project))
			return false
		}
	}
	if principal.Role < min {
		writeError(w, http.StatusForbidden, fmt.Sprintf("token %q has role %s, need %s", principal.Subject, principal.Role, min))
		return false
	}
	return true
}

// AllowQuery authorizes a listing request whose project filter may be empty
// (docs/activity-scoping.md §5): activity lists are global by default and the
// server constrains them to the principal's visible projects. A concrete
// project behaves exactly like Allow. An empty one is no longer a 403 for
// scoped principals — the handler receives the principal back and must apply
// AllowedProjects() itself; skipping that step would turn "all MY projects"
// into "all projects", so callers cannot ignore the returned value.
func (g *Gate) AllowQuery(w http.ResponseWriter, r *http.Request, min Role, project string) (Principal, bool) {
	principal, authenticated := r.Context().Value(contextKey{}).(Principal)
	if !authenticated {
		if g.Enabled() {
			// Enabled gate but no principal: the handler was mounted without
			// the Authenticate middleware. Fail closed.
			writeError(w, http.StatusUnauthorized, "a valid bearer token is required")
			return Principal{}, false
		}
		return Principal{Subject: "anonymous", Role: RoleAdmin, Projects: []string{"*"}}, true
	}
	if !g.Enabled() {
		return principal, true
	}
	if project != "" && !principal.AllowsProject(project) {
		writeError(w, http.StatusForbidden, fmt.Sprintf("token %q has no access to project %q", principal.Subject, project))
		return Principal{}, false
	}
	if principal.Role < min {
		writeError(w, http.StatusForbidden, fmt.Sprintf("token %q has role %s, need %s", principal.Subject, principal.Role, min))
		return Principal{}, false
	}
	return principal, true
}

// FromContext returns the authenticated principal when the gate is enabled.
func FromContext(ctx context.Context) (Principal, bool) {
	principal, ok := ctx.Value(contextKey{}).(Principal)
	return principal, ok && principal.Subject != "anonymous"
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// LoadFileSecrets resolves the <name>_FILE convention into the plain env
// vars before any configuration reads them: when name itself is unset and
// <name>_FILE points at a readable file, the file's trimmed content becomes
// the value. This is how docker compose secrets (and most orchestration
// systems) hand secrets to a process without putting them in the
// environment. A plain env value always wins; an unreadable file is an
// error, not a silent skip.
func LoadFileSecrets(names ...string) error {
	for _, name := range names {
		if os.Getenv(name) != "" {
			continue
		}
		path := strings.TrimSpace(os.Getenv(name + "_FILE"))
		if path == "" {
			continue
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read secret file for %s: %w", name, err)
		}
		value := strings.TrimSpace(string(content))
		if value == "" {
			return fmt.Errorf("secret file for %s is empty", name)
		}
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("set %s from secret file: %w", name, err)
		}
	}
	return nil
}

// Merge returns a new Gate that accepts tokens from both g and other.
// If either gate is nil or disabled, the other is returned as-is.
func (g *Gate) Merge(other *Gate) *Gate {
	if !g.Enabled() && !other.Enabled() {
		return nil
	}
	if !g.Enabled() {
		return other
	}
	if !other.Enabled() {
		return g
	}
	merged := &Gate{byToken: make(map[string]Principal), internalToken: g.internalToken}
	for token, p := range g.byToken {
		merged.byToken[token] = p
	}
	for token, p := range other.byToken {
		merged.byToken[token] = p
	}
	// Preserve the reloadable database tokens of the receiver: Merge builds
	// a fresh gate and must not silently drop them.
	merged.SetDBTokens(g.dbTokensSnapshot())
	return merged
}
