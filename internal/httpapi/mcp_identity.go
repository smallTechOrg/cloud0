package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/smallTechOrg/cloud0/internal/zer0"
)

// Identity on MCP tool calls (Zer0 identity contract v1, section A). Zer0
// keeps sending the bearer token (service authentication) and adds
// X-Zer0-Identity, a JWT naming the person asking and their cloud0 roles.
//
//   - Every tools/call must carry it: verified (signature from Zer0's JWKS,
//     iss, aud = cloud0, exp/iat with 60 s skew, typ, tenant =
//     CLOUD0_ZER0_TENANT) and the tool's role enforced (reads: viewer+;
//     writes: editor+, admin for refresh and infra pull requests).
//   - Without it, or with no Zer0 issuer to verify against, the call is
//     refused.
//
// A refusal is a tool result with isError and a plain reason, never a
// JSON-RPC error. tools/list, initialize and ping are not filtered. The token
// is never logged: only sub, tenant, tool and the decision.

const (
	mcpNoAccess      = "You don't have access to cloud0. Ask a Zer0 admin."
	mcpNoIdentity    = "cloud0 needs to know who is asking, and this call carried no Zer0 identity. Ask through Zer0."
	mcpBadIdentity   = "Your Zer0 identity could not be verified, so cloud0 refused the call. Try again; if it keeps failing, tell a Zer0 admin."
	mcpOtherTenant   = "You don't have access to cloud0 in this organisation. Ask a Zer0 admin."
	mcpIssuerOffline = "cloud0 could not check your Zer0 identity right now (Zer0's signing keys did not load). Try again shortly."
	mcpNoIssuer      = "cloud0 cannot check Zer0 identities: CLOUD0_ZER0_ISSUER and CLOUD0_ZER0_TENANT are not set. Tell a cloud0 admin."
)

type mcpIdentityKey struct{}

// mcpWho is the verified identity of the tool call in ctx (nil outside one).
func mcpWho(ctx context.Context) *zer0.Identity {
	id, _ := ctx.Value(mcpIdentityKey{}).(*zer0.Identity)
	return id
}

// mcpIdentity returns the verified identity when the call may run, else
// the refusal shown to the caller.
func (d Deps) mcpIdentity(r *http.Request, tool *mcpTool) (*zer0.Identity, string) {
	need := tool.minRole
	if need == "" {
		need = zer0.RoleViewer
	}
	raw := strings.TrimSpace(r.Header.Get(zer0.IdentityHeader))
	if raw == "" {
		d.Logger.Info("mcp identity", "tool", tool.name, "identity", "none", "decision", "refused: identity required")
		return nil, mcpNoIdentity
	}
	if d.Zer0 == nil {
		// Nothing to verify against (cloud0 serve never starts like this).
		d.Logger.Warn("mcp identity", "tool", tool.name, "decision", "refused: CLOUD0_ZER0_ISSUER/TENANT unset")
		return nil, mcpNoIssuer
	}
	id, err := d.Zer0.VerifyIdentity(r.Context(), raw)
	if err != nil {
		reason := mcpBadIdentity
		switch {
		case errors.Is(err, zer0.ErrWrongTenant):
			reason = mcpOtherTenant
		case errors.Is(err, zer0.ErrUnavailable):
			reason = mcpIssuerOffline
		}
		d.Logger.Warn("mcp identity", "tool", tool.name, "decision", "refused: invalid identity", "err", err.Error())
		return nil, reason
	}
	if !id.Has(need) {
		d.Logger.Info("mcp identity", "sub", id.Subject, "tenant", id.Tenant, "tool", tool.name, "roles", id.Roles,
			"decision", "refused: needs "+need)
		return nil, mcpNoAccess
	}
	d.Logger.Info("mcp identity", "sub", id.Subject, "tenant", id.Tenant, "tool", tool.name, "role", id.Role(), "decision", "allowed")
	return &id, ""
}
