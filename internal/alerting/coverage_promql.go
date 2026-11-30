package alerting

import (
	"regexp"
	"strings"
)

// PromQL conditions (conditionPrometheusQueryLanguage) name Cloud Monitoring
// metrics in PromQL form: the first "/" becomes ":" and every other "." or "/"
// becomes "_", so run.googleapis.com/request_count is
// run_googleapis_com:request_count and
// compute.googleapis.com/instance/cpu/utilization is
// compute_googleapis_com:instance_cpu_utilization. The reverse mapping is
// ambiguous (underscores in the path), so coverage compares in PromQL form.
// The UTF-8 selector form {"run.googleapis.com/request_count", ...} is also
// understood.
//
// A condition covers a resource when some selector of the wanted metric
// qualifies and every selector of that metric in the query admits the
// resource: its monitored_resource matcher (if any) names the expected
// resource type and its resource-name matchers (service_name, instance_id,
// instance_name, database_id) accept one of the resource's names. A selector
// without a name matcher admits every resource of its type. Requiring every
// selector to admit the resource is conservative for "and" (the common
// count-and-ratio shape) and may under-report an "or" of per-resource
// selectors.

// promSelector is one metric selector of a PromQL query.
type promSelector struct {
	metric   string // PromQL form, lower case
	matchers []promMatcher
}

type promMatcher struct {
	label, op, value string
}

// promCond is a parsed PromQL condition.
type promCond struct {
	sels []promSelector
}

// promNameLabels are the labels that narrow a selector to named resources.
var promNameLabels = map[string]bool{"service_name": true, "instance_id": true, "instance_name": true, "database_id": true}

var (
	promMetricRE = regexp.MustCompile(`[a-z0-9_]+_googleapis_com:[a-z0-9_]+`)
	promMatchRE  = regexp.MustCompile(`^\s*("[^"]*"|[a-z_][a-z0-9_]*)\s*(=~|!~|!=|=)\s*"((?:[^"\\]|\\.)*)"\s*$`)
)

// promMetricName maps a Cloud Monitoring metric type (or prefix) to PromQL form.
func promMetricName(metric string) string {
	m := strings.ToLower(metric)
	if i := strings.Index(m, "/"); i >= 0 {
		m = m[:i] + ":" + m[i+1:]
	}
	return strings.NewReplacer(".", "_", "/", "_").Replace(m)
}

// parsePromQL returns the Cloud Monitoring metric selectors of a lower-cased
// PromQL query, or nil when it has none (not a PromQL condition we understand).
func parsePromQL(q string) *promCond {
	var sels []promSelector
	// name{...} or bare name
	for _, loc := range promMetricRE.FindAllStringIndex(q, -1) {
		if loc[0] > 0 && isPromIdent(q[loc[0]-1]) {
			continue
		}
		s := promSelector{metric: q[loc[0]:loc[1]]}
		rest := q[loc[1]:]
		if t := strings.TrimLeft(rest, " \t\n"); strings.HasPrefix(t, "{") {
			if end := promBraceEnd(t); end > 0 {
				s.matchers, _ = parsePromMatchers(t[1:end])
			}
		}
		sels = append(sels, s)
	}
	// {"metric.type/path", ...}
	for i := 0; i < len(q); i++ {
		if q[i] != '{' || (i > 0 && isPromIdent(q[i-1])) {
			continue
		}
		end := promBraceEnd(q[i:])
		if end <= 0 {
			continue
		}
		ms, bare := parsePromMatchers(q[i+1 : i+end])
		if strings.Contains(bare, ".googleapis.com/") {
			sels = append(sels, promSelector{metric: promMetricName(bare), matchers: ms})
		}
	}
	if len(sels) == 0 {
		return nil
	}
	return &promCond{sels: sels}
}

func isPromIdent(c byte) bool {
	return c == '_' || c == ':' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z'
}

// promBraceEnd returns the index of the "}" closing s[0] == "{", skipping quoted strings.
func promBraceEnd(s string) int {
	inQ := false
	for i := 1; i < len(s); i++ {
		switch {
		case inQ && s[i] == '\\':
			i++
		case s[i] == '"':
			inQ = !inQ
		case !inQ && s[i] == '}':
			return i
		}
	}
	return -1
}

// parsePromMatchers parses the inside of {...}; bare is an unlabelled quoted
// metric name (UTF-8 selector form), if any.
func parsePromMatchers(body string) (ms []promMatcher, bare string) {
	var parts []string
	inQ, start := false, 0
	for i := 0; i < len(body); i++ {
		switch {
		case inQ && body[i] == '\\':
			i++
		case body[i] == '"':
			inQ = !inQ
		case !inQ && body[i] == ',':
			parts = append(parts, body[start:i])
			start = i + 1
		}
	}
	parts = append(parts, body[start:])
	for _, p := range parts {
		t := strings.TrimSpace(p)
		if t == "" {
			continue
		}
		if m := promMatchRE.FindStringSubmatch(t); m != nil {
			label := strings.Trim(m[1], `"`)
			if label == "__name__" && m[2] == "=" {
				bare = m[3]
				continue
			}
			ms = append(ms, promMatcher{label: label, op: m[2], value: m[3]})
		} else if len(t) >= 2 && t[0] == '"' && t[len(t)-1] == '"' {
			bare = t[1 : len(t)-1]
		}
	}
	return ms, bare
}

func (m promMatcher) accepts(v string) bool {
	switch m.op {
	case "=":
		return v == m.value
	case "!=":
		return v != m.value
	case "=~", "!~":
		re, err := regexp.Compile("^(?:" + m.value + ")$")
		if err != nil {
			return true // unparseable: do not claim the resource is excluded
		}
		return re.MatchString(v) == (m.op == "=~")
	}
	return true
}

// admits reports whether the selector's monitored_resource and resource-name
// matchers accept a resource of resType with one of names.
func (s promSelector) admits(resType string, names []string) bool {
	for _, m := range s.matchers {
		switch {
		case m.label == "monitored_resource":
			if !m.accepts(resType) {
				return false
			}
		case promNameLabels[m.label]:
			ok := false
			for _, n := range names {
				if m.accepts(strings.ToLower(n)) {
					ok = true
					break
				}
			}
			if !ok {
				return false
			}
		}
	}
	return true
}

// covers: some selector of metric (a type or a type prefix) satisfies qualify,
// and every selector of that metric admits the resource.
func (pc *promCond) covers(metric, resType string, names []string, qualify func(promSelector) bool) bool {
	want := promMetricName(metric)
	found := false
	for _, s := range pc.sels {
		if !strings.HasPrefix(s.metric, want) {
			continue
		}
		if !s.admits(resType, names) {
			return false
		}
		if qualify == nil || qualify(s) {
			found = true
		}
	}
	return found
}

// promIs5xx: the selector restricts to server errors.
func promIs5xx(s promSelector) bool {
	for _, m := range s.matchers {
		switch m.label {
		case "response_code_class":
			if (m.op == "=" || m.op == "=~") && strings.Contains(m.value, "5xx") {
				return true
			}
		case "response_code":
			if (m.op == "=" || m.op == "=~") && strings.HasPrefix(m.value, "5") {
				return true
			}
		}
	}
	return false
}
