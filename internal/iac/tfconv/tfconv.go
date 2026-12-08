// Package tfconv converts Cloud Monitoring / Cloud Billing Budgets REST JSON
// (camelCase, as built by internal/alerting or read live from GCP) into
// Terraform JSON-syntax files for the Google provider (v6): one file per
// cloud0-managed object, e.g. cloud0_policy_vm_cpu_high.tf.json holding
// {"resource":{"google_monitoring_alert_policy":{"cloud0_vm_cpu_high":{…}}}}.
//
// The conversion is schema-driven: every REST field must be known (mapped to
// a provider argument or listed as output-only and dropped), so no config is
// ever silently lost. The package is pure: no I/O.
package tfconv

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Terraform resource types and the name prefix of every cloud0 resource.
const (
	TypePolicy = "google_monitoring_alert_policy"
	TypeUptime = "google_monitoring_uptime_check_config"
	TypeBudget = "google_billing_budget"
	NamePrefix = "cloud0_"
)

// File kinds returned by KindOfFile.
const (
	KindPolicy = "policy"
	KindUptime = "uptime"
	KindBudget = "budget"
)

// fileComment is written as the "//" property of every generated file.
const fileComment = "Managed by cloud0. Edit through cloud0 or by hand; cloud0 rewrites this file on its next change."

const (
	maxKeyLen  = 60
	fileSuffix = ".tf.json"
)

// Options tune one conversion.
type Options struct {
	// Project sets "project" on monitoring resources when non-empty.
	Project string
	// BillingAccount is the budget's billing account (required for budgets);
	// a "billingAccounts/" prefix is stripped.
	BillingAccount string
	// ImportID, when non-empty, adds an import block adopting the live object.
	ImportID string
	// UptimeRefs maps an uptime check id to the tfconv key of the
	// cloud0-managed check: a quoted occurrence of the id in a policy filter
	// becomes a reference to that resource's uptime_check_id.
	UptimeRefs map[string]string
	// AutoClose is the alert_strategy.auto_close an alert policy gets when
	// its REST body sets none (e.g. the value of the file being rewritten);
	// "" means DefaultAutoClose.
	AutoClose string
}

// DefaultAutoClose is the auto_close of every alert policy cloud0 writes to
// the infra repo whose draft sets none: an incident whose condition stops
// reporting data closes after 30 minutes instead of staying open for days.
const DefaultAutoClose = "1800s"

// Key returns a stable, filename- and identifier-safe slug of the non-empty
// parts joined by "_".
func Key(parts ...string) string {
	var b strings.Builder
	under := false
	for _, p := range parts {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if b.Len() > 0 {
			under = true
		}
		for _, r := range strings.ToLower(p) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				if under && b.Len() > 0 {
					b.WriteByte('_')
				}
				under = false
				b.WriteRune(r)
			} else {
				under = true
			}
		}
	}
	s := b.String()
	if s == "" {
		s = "x"
	}
	if s[0] >= '0' && s[0] <= '9' {
		s = "x" + s
	}
	if len(s) > maxKeyLen {
		sum := sha256.Sum256([]byte(s))
		s = strings.TrimRight(s[:51], "_") + "_" + hex.EncodeToString(sum[:])[:8]
	}
	return s
}

// ResourceName is the Terraform resource name of key.
func ResourceName(key string) string { return NamePrefix + key }

// Address is the Terraform address of key's resource of type typ.
func Address(typ, key string) string { return typ + "." + ResourceName(key) }

// PolicyFile is the file name of a cloud0 alert policy.
func PolicyFile(key string) string { return NamePrefix + KindPolicy + "_" + key + fileSuffix }

// UptimeFile is the file name of a cloud0 uptime check.
func UptimeFile(key string) string { return NamePrefix + KindUptime + "_" + key + fileSuffix }

// BudgetFile is the file name of a cloud0 budget.
func BudgetFile(key string) string { return NamePrefix + KindBudget + "_" + key + fileSuffix }

// KindOfFile parses a file name (base name, no directory) produced by
// PolicyFile/UptimeFile/BudgetFile.
func KindOfFile(name string) (kind, key string, ok bool) {
	if !strings.HasPrefix(name, NamePrefix) || !strings.HasSuffix(name, fileSuffix) {
		return "", "", false
	}
	rest := strings.TrimSuffix(strings.TrimPrefix(name, NamePrefix), fileSuffix)
	for _, k := range []string{KindPolicy, KindUptime, KindBudget} {
		if strings.HasPrefix(rest, k+"_") {
			key = strings.TrimPrefix(rest, k+"_")
			if key == "" || Key(key) != key {
				return "", "", false
			}
			return k, key, true
		}
	}
	return "", "", false
}

// TypeOfKind maps a file kind to its Terraform resource type.
func TypeOfKind(kind string) string {
	switch kind {
	case KindPolicy:
		return TypePolicy
	case KindUptime:
		return TypeUptime
	case KindBudget:
		return TypeBudget
	}
	return ""
}

// AlertPolicy converts an AlertPolicy REST body.
func AlertPolicy(key string, rest json.RawMessage, o Options) ([]byte, error) {
	c := converter{refs: uptimeRefs(o.UptimeRefs)}
	attrs, err := c.object(rest, policySchema, "")
	if err != nil {
		return nil, fmt.Errorf("tfconv: alert policy: %w", err)
	}
	withAutoClose(attrs, o.AutoClose)
	if o.Project != "" {
		attrs["project"] = escape(o.Project)
	}
	return render(TypePolicy, key, attrs, o.ImportID)
}

// withAutoClose sets alert_strategy.auto_close when the body has none.
func withAutoClose(attrs map[string]any, fallback string) {
	if fallback == "" {
		fallback = DefaultAutoClose
	}
	as, _ := attrs["alert_strategy"].(map[string]any)
	if as == nil {
		as = map[string]any{}
	}
	if v, _ := as["auto_close"].(string); v != "" {
		return
	}
	as["auto_close"] = escape(fallback)
	attrs["alert_strategy"] = as
}

// ExistingAutoClose returns alert_strategy.auto_close of the alert policy
// resource at address in a .tf.json file cloud0 (or a person) wrote, so a
// rewrite keeps it; "" when there is none. alert_strategy may be an object
// or a one-element list (both are valid Terraform JSON).
func ExistingAutoClose(content []byte, key string) string {
	var f struct {
		Resource map[string]map[string]map[string]json.RawMessage `json:"resource"`
	}
	if json.Unmarshal(content, &f) != nil {
		return ""
	}
	raw := f.Resource[TypePolicy][ResourceName(key)]["alert_strategy"]
	var obj struct {
		AutoClose string `json:"auto_close"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.AutoClose != "" {
		return obj.AutoClose
	}
	var list []struct {
		AutoClose string `json:"auto_close"`
	}
	if json.Unmarshal(raw, &list) == nil {
		for _, o := range list {
			if o.AutoClose != "" {
				return o.AutoClose
			}
		}
	}
	return ""
}

// UptimeCheck converts an UptimeCheckConfig REST body.
func UptimeCheck(key string, rest json.RawMessage, o Options) ([]byte, error) {
	c := converter{}
	attrs, err := c.object(rest, uptimeSchema, "")
	if err != nil {
		return nil, fmt.Errorf("tfconv: uptime check: %w", err)
	}
	if o.Project != "" {
		attrs["project"] = escape(o.Project)
	}
	return render(TypeUptime, key, attrs, o.ImportID)
}

// Budget converts a Budget REST body.
func Budget(key string, rest json.RawMessage, o Options) ([]byte, error) {
	acct := strings.TrimPrefix(strings.TrimSpace(o.BillingAccount), "billingAccounts/")
	if acct == "" {
		return nil, errors.New("tfconv: budget: a billing account is required")
	}
	c := converter{}
	attrs, err := c.object(rest, budgetSchema, "")
	if err != nil {
		return nil, fmt.Errorf("tfconv: budget: %w", err)
	}
	attrs["billing_account"] = escape(acct)
	return render(TypeBudget, key, attrs, o.ImportID)
}

func render(typ, key string, attrs map[string]any, importID string) ([]byte, error) {
	if Key(key) != key {
		return nil, fmt.Errorf("tfconv: key %q is not a valid slug (use Key)", key)
	}
	doc := map[string]any{
		"//":       fileComment,
		"resource": map[string]any{typ: map[string]any{ResourceName(key): attrs}},
	}
	if importID != "" {
		doc["import"] = []any{map[string]any{"to": Address(typ, key), "id": escape(importID)}}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("tfconv: encode: %w", err)
	}
	return buf.Bytes(), nil
}

// ---- schema-driven conversion ------------------------------------------------

type fieldKind int

const (
	kAttr      fieldKind = iota // scalar or list of scalars
	kMap                        // map(string): keys kept as is
	kBlock                      // single nested block → object
	kBlocks                     // repeated nested block → array of objects
	kDrop                       // output-only: dropped
	kFilter                     // string attribute subject to uptime references
	kTrue                       // empty message meaning "set" → true (lastPeriodAmount)
	kLabelList                  // map<string, ListValue> → map(string) (single value per key)
)

type field struct {
	kind     fieldKind
	name     string // Terraform name; "" = snake_case of the REST key
	children schema
}

type schema map[string]field

func attr() field           { return field{kind: kAttr} }
func mapAttr() field        { return field{kind: kMap} }
func drop() field           { return field{kind: kDrop} }
func filter() field         { return field{kind: kFilter} }
func block(s schema) field  { return field{kind: kBlock, children: s} }
func blocks(s schema) field { return field{kind: kBlocks, children: s} }
func renamed(n string, f field) field {
	f.name = n
	return f
}

type converter struct {
	refs []ref
}

type ref struct{ quoted, expr string }

func uptimeRefs(m map[string]string) []ref {
	out := make([]ref, 0, len(m))
	for id, key := range m {
		if id == "" || key == "" {
			continue
		}
		q, _ := json.Marshal(id)
		out = append(out, ref{quoted: string(q), expr: `"${` + Address(TypeUptime, key) + `.uptime_check_id}"`})
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].quoted) != len(out[j].quoted) {
			return len(out[i].quoted) > len(out[j].quoted)
		}
		return out[i].quoted < out[j].quoted
	})
	return out
}

func decode(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	return v, nil
}

func (c converter) object(raw json.RawMessage, s schema, path string) (map[string]any, error) {
	v, err := decode(raw)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("body must be a JSON object")
	}
	return c.convObj(m, s, path)
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

func (c converter) convObj(m map[string]any, s schema, path string) (map[string]any, error) {
	out := map[string]any{}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := m[k]
		p := join(path, k)
		f, ok := s[k]
		if !ok {
			return nil, fmt.Errorf("unsupported field %s (no Terraform mapping)", p)
		}
		if f.kind == kDrop || v == nil {
			continue
		}
		name := f.name
		if name == "" {
			name = snake(k)
		}
		conv, err := c.convField(f, v, p)
		if err != nil {
			return nil, err
		}
		out[name] = conv
	}
	return out, nil
}

func (c converter) convField(f field, v any, p string) (any, error) {
	switch f.kind {
	case kAttr:
		return scalarOrList(v, p)
	case kFilter:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s must be a string", p)
		}
		s = escape(s)
		for _, r := range c.refs {
			s = strings.ReplaceAll(s, r.quoted, r.expr)
		}
		return s, nil
	case kMap:
		mm, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be an object (map)", p)
		}
		out := map[string]any{}
		for mk, mv := range mm {
			sv, err := scalar(mv, p+"."+mk)
			if err != nil {
				return nil, err
			}
			out[escape(mk)] = sv
		}
		return out, nil
	case kLabelList:
		mm, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be an object (map)", p)
		}
		out := map[string]any{}
		for mk, mv := range mm {
			if lv, ok := mv.(map[string]any); ok { // protobuf ListValue as {"values": [...]}
				mv = lv["values"]
			}
			if arr, ok := mv.([]any); ok {
				if len(arr) != 1 {
					return nil, fmt.Errorf("%s.%s: Terraform supports exactly one value per label", p, mk)
				}
				mv = arr[0]
			}
			sv, err := scalar(mv, p+"."+mk)
			if err != nil {
				return nil, err
			}
			out[escape(mk)] = sv
		}
		return out, nil
	case kTrue:
		if _, ok := v.(map[string]any); !ok {
			return nil, fmt.Errorf("%s must be an object", p)
		}
		return true, nil
	case kBlock:
		mm, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be an object", p)
		}
		return c.convObj(mm, f.children, p)
	case kBlocks:
		arr, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("%s must be an array", p)
		}
		out := make([]any, 0, len(arr))
		for i, e := range arr {
			mm, ok := e.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s[%d] must be an object", p, i)
			}
			o, err := c.convObj(mm, f.children, fmt.Sprintf("%s[%d]", p, i))
			if err != nil {
				return nil, err
			}
			out = append(out, o)
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s: unknown field kind", p)
}

func scalar(v any, p string) (any, error) {
	switch x := v.(type) {
	case string:
		return escape(x), nil
	case json.Number, bool:
		return x, nil
	}
	return nil, fmt.Errorf("%s must be a scalar value", p)
}

func scalarOrList(v any, p string) (any, error) {
	arr, ok := v.([]any)
	if !ok {
		return scalar(v, p)
	}
	out := make([]any, 0, len(arr))
	for i, e := range arr {
		s, err := scalar(e, fmt.Sprintf("%s[%d]", p, i))
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// escape keeps literal "${" and "%{" from being read as Terraform template
// sequences.
func escape(s string) string {
	s = strings.ReplaceAll(s, "${", "$${")
	return strings.ReplaceAll(s, "%{", "%%{")
}

// snake converts camelCase to snake_case.
func snake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r - 'A' + 'a')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
