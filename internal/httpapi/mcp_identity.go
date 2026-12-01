package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/smallTechOrg/cloud0/internal/zer0"
)

// Identity on MCP tool calls (Zer0 identity contract v1, section A). Zer0
// keeps sending the bearer token (service authentication) and adds
// X-Zer0-Identity, a JWT naming the person asking and their cloud0 roles.
//
//   - With the header: always verified (signature from Zer0's JWKS, iss,
//     aud = cloud0, exp/iat with 60 s skew, typ, tenant = CLOUD0_ZER0_TENANT)
//     and the tool's role enforced (every tool is a read: viewer+).
//   - Without it: refused when CLOUD0_REQUIRE_IDENTITY=true; otherwise the
//     call runs as before and is logged as "no identity".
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
)

// mcpIdentity returns "" when the call may run, else the refusal shown to
// the caller.
func (d Deps) mcpIdentity(r *http.Request, tool *mcpTool) string {
	need := tool.minRole
	if need == "" {
		need = zer0.RoleViewer
	}
	raw := strings.TrimSpace(r.Header.Get(zer0.IdentityHeader))
	if raw == "" {
		if d.Config.RequireIdentity {
			d.Logger.Info("mcp identity", "tool", tool.name, "identity", "none", "decision", "refused: identity required")
			return mcpNoIdentity
		}
		d.Logger.Info("mcp identity", "tool", tool.name, "identity", "no identity", "decision", "allowed (legacy)")
		return ""
	}
	if d.Zer0 == nil {
		// Zer0 is sending identities before this deployment knows its issuer:
		// nothing to verify against (RequireIdentity cannot be on here).
		d.Logger.Warn("mcp identity", "tool", tool.name, "identity", "ignored: CLOUD0_ZER0_ISSUER/TENANT unset", "decision", "allowed (legacy)")
		return ""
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
		return reason
	}
	if !id.Has(need) {
		d.Logger.Info("mcp identity", "sub", id.Subject, "tenant", id.Tenant, "tool", tool.name, "roles", id.Roles,
			"decision", "refused: needs "+need)
		return mcpNoAccess
	}
	d.Logger.Info("mcp identity", "sub", id.Subject, "tenant", id.Tenant, "tool", tool.name, "role", id.Role(), "decision", "allowed")
	return ""
}
