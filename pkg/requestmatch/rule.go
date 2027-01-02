// Package requestmatch evaluates channel rules against immutable client input.
package requestmatch

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/shopspring/decimal"
	"github.com/tidwall/gjson"
)

type Rule struct {
	Version       int  `json:"version"`
	Enabled       bool `json:"enabled"`
	SkipWhenBound bool `json:"skip_when_bound,omitempty"`
	Scope         struct {
		Method string   `json:"method,omitempty"`
		Path   string   `json:"path,omitempty"`
		Mode   string   `json:"mode"`
		Models []string `json:"models,omitempty"`
	} `json:"scope"`
	Root *Node `json:"root"`
}
type Node struct {
	Name     string            `json:"name,omitempty"`
	Op       string            `json:"op"`
	Source   string            `json:"source,omitempty"`
	Field    string            `json:"field,omitempty"`
	Type     string            `json:"type,omitempty"`
	Value    common.RawMessage `json:"value,omitempty"`
	Children []Node            `json:"children,omitempty"`
	pattern  *regexp.Regexp
}

var ErrInvalid = errors.New("Invalid request matching rule")

func Parse(setting *string) (*Rule, error) {
	if setting == nil || *setting == "" {
		return nil, nil
	}
	if !strings.Contains(*setting, "\\") && !strings.Contains(strings.ToLower(*setting), "request_matching") && gjson.Valid(*setting) && gjson.Parse(*setting).IsObject() {
		return nil, nil
	}
	var s struct {
		Rule common.RawMessage `json:"request_matching"`
	}
	if !gjson.Parse(*setting).IsObject() || common.UnmarshalJsonStr(*setting, &s) != nil {
		return nil, ErrInvalid
	}
	if len(s.Rule) == 0 {
		return nil, nil
	}
	count := 0
	gjson.Parse(*setting).ForEach(func(k, v gjson.Result) bool {
		if strings.EqualFold(k.Str, "request_matching") {
			count++
		}
		return true
	})
	if count != 1 {
		return nil, ErrInvalid
	}
	return Decode(s.Rule)
}

func Decode(data []byte) (*Rule, error) {
	var r Rule
	if len(data) > 16384 || !gjson.ValidBytes(data) {
		return nil, ErrInvalid
	}
	if !gjson.GetBytes(data, "enabled").Exists() || (gjson.GetBytes(data, "enabled").Type != gjson.True && gjson.GetBytes(data, "enabled").Type != gjson.False) {
		return nil, ErrInvalid
	}
	if common.Unmarshal(data, &r) != nil || (r.Version != 1 && r.Version != 2) || !unique(gjson.ParseBytes(data), 0, nil) {
		return nil, ErrInvalid
	}
	raw := gjson.ParseBytes(data)
	if r.Version == 2 {
		if !onlyFields(raw, "version", "enabled", "skip_when_bound", "scope", "root") || !onlyFields(raw.Get("scope"), "mode", "method", "path", "models") || !raw.Get("root").Exists() {
			return nil, ErrInvalid
		}
		if skip := raw.Get("skip_when_bound"); skip.Exists() && skip.Type != gjson.True && skip.Type != gjson.False {
			return nil, ErrInvalid
		}
		if models := raw.Get("scope.models"); models.Exists() && !models.IsArray() {
			return nil, ErrInvalid
		}
		if raw.Get("scope.method").Exists() && !slices.Contains([]string{"POST", "GET", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}, r.Scope.Method) {
			return nil, ErrInvalid
		}
		if raw.Get("scope.path").Exists() && (!strings.HasPrefix(r.Scope.Path, "/") || strings.ContainsAny(r.Scope.Path, " ?#\r\n\t") || len(r.Scope.Path) > 256) {
			return nil, ErrInvalid
		}
		if r.Root != nil && !validShape(raw.Get("root"), 1) {
			return nil, ErrInvalid
		}
	} else if r.SkipWhenBound || r.Scope.Method != "" || r.Scope.Path != "" {
		return nil, ErrInvalid
	}
	switch r.Scope.Mode {
	case "all":
		if len(r.Scope.Models) > 0 {
			return nil, ErrInvalid
		}
	case "selected":
		if len(r.Scope.Models) == 0 {
			return nil, ErrInvalid
		}
		for _, m := range r.Scope.Models {
			if strings.TrimSpace(m) == "" {
				return nil, ErrInvalid
			}
		}
	default:
		return nil, ErrInvalid
	}
	leaves := 0
	if r.Root == nil {
		if r.Enabled {
			return nil, ErrInvalid
		}
	} else if len(r.Root.Children) == 0 || !r.Root.valid(1, &leaves, r.Version) {
		return nil, ErrInvalid
	}
	return &r, nil
}

func onlyFields(v gjson.Result, fields ...string) bool {
	if !v.IsObject() {
		return false
	}
	ok := true
	v.ForEach(func(k, x gjson.Result) bool {
		ok = slices.Contains(fields, k.Str) && (x.Type != gjson.Null || k.Str == "root")
		return ok
	})
	return ok
}

func validShape(v gjson.Result, depth int) bool {
	if depth > 9 {
		return false
	}
	if !v.Get("children").Exists() {
		return onlyFields(v, "op", "source", "field", "type", "value") && (!v.Get("type").Exists() || v.Get("type").Str != "")
	}
	if !onlyFields(v, "op", "name", "children") || !v.Get("children").IsArray() || len(v.Get("name").Str) > 128 {
		return false
	}
	for _, child := range v.Get("children").Array() {
		if !validShape(child, depth+1) {
			return false
		}
	}
	return true
}

func (r *Rule) InScope(model, method, path string) bool {
	return r.Applies(model) && (r.Scope.Method == "" || r.Scope.Method == method) && (r.Scope.Path == "" || r.Scope.Path == path)
}

// Decide is shared by routing and the read-only trial. A bypass is eligible but
// is not a rule match for same-priority selection.
func (r *Rule) Decide(in *Input, bound bool, steps *[]Step) string {
	if !r.InScope(in.Model, in.Method, in.Path) {
		return "not_applicable"
	}
	if r.Version == 2 && r.SkipWhenBound && bound {
		*steps = append(*steps, Step{Path: "root", Result: "skipped", Reason: "bound_channel"})
		return "skipped"
	}
	if r.Root.EvaluateForChannel(in, r.Version == 1 && bound, steps) {
		return "matched"
	}
	return "excluded"
}

func (r *Rule) Applies(model string) bool {
	return r != nil && r.Enabled && (r.Scope.Mode == "all" || slices.Contains(r.Scope.Models, model))
}

func number(v gjson.Result) (decimal.Decimal, bool) {
	if v.Type != gjson.Number || len(v.Raw) > 128 {
		return decimal.Zero, false
	}
	d, err := decimal.NewFromString(v.Raw)
	return d, err == nil && d.Exponent() >= -1024 && d.Exponent() <= 1024
}

func (n *Node) valid(depth int, leaves *int, version int) bool {
	if n.Op == "all" || n.Op == "any" {
		if depth > 4*version || len(n.Children) == 0 || n.Source != "" || n.Field != "" || n.Type != "" || len(n.Value) != 0 {
			return false
		}
		for i := range n.Children {
			if !n.Children[i].valid(depth+1, leaves, version) {
				return false
			}
		}
		return true
	}
	*leaves++
	if *leaves > 32*version || len(n.Children) != 0 || len(n.Field) > 256 || strings.ContainsAny(n.Field, "*[]") {
		return false
	}
	for part := range strings.SplitSeq(n.Field, ".") {
		if strings.TrimSpace(part) == "" {
			return false
		}
	}
	switch n.Source {
	case "header":
		if version < 2 || !strings.EqualFold(n.Field, "User-Agent") || n.Type != "string" || !slices.Contains([]string{"eq", "in", "regex"}, n.Op) {
			return false
		}
	case "request":
		if !slices.Contains([]string{"protocol", "path", "model"}, n.Field) || n.Type != "string" {
			return false
		}
	case "feature":
		switch n.Field {
		case "input_tokens", "user_text_bytes", "last_user_text_bytes", "last_user_text_blocks":
			if n.Type != "integer" {
				return false
			}
		case "first_turn", "has_assistant_history":
			if n.Type != "boolean" {
				return false
			}
		default:
			return false
		}
	case "body":
		switch n.Op {
		case "exists", "absent", "exists_recursive", "absent_recursive":
			return len(n.Value) == 0 && n.Type == "" && (!strings.HasSuffix(n.Op, "_recursive") || !strings.Contains(n.Field, "."))
		}
	default:
		return false
	}
	v := gjson.ParseBytes(n.Value)
	eq := n.Op == "eq" || n.Op == "ne"
	switch n.Type {
	case "string":
		if version == 2 && n.Op == "in" {
			if !v.IsArray() || len(v.Array()) == 0 {
				return false
			}
			for _, item := range v.Array() {
				if item.Type != gjson.String || item.Str == "" {
					return false
				}
			}
			return true
		}
		if v.Type != gjson.String {
			return false
		}
		if n.Op == "regex" && len(v.Str) <= 512 {
			if n.Source == "header" && v.Str == "" {
				return false
			}
			var err error
			n.pattern, err = regexp.Compile(v.Str)
			return err == nil
		}
		return eq || n.Op == "contains" || n.Op == "not_contains"
	case "boolean":
		return eq && (v.Type == gjson.True || v.Type == gjson.False)
	case "array", "object":
		if n.Type == "object" && version < 2 {
			return false
		}
		if n.Op == "empty" || n.Op == "not_empty" {
			return len(n.Value) == 0
		}
		if !strings.HasPrefix(n.Op, "len_") || n.Op == "len_ne" {
			return false
		}
	case "number", "integer":
		if strings.HasPrefix(n.Op, "len_") {
			return false
		}
	default:
		return false
	}
	d, ok := number(v)
	return ok && (n.Type == "number" || d.IsInteger() && !d.IsNegative()) && slices.Contains([]string{"eq", "ne", "gt", "lt", "gte", "lte"}, strings.TrimPrefix(n.Op, "len_"))
}

// Reject ambiguous objects. Index key names once, without interpreting strings as JSON.
func unique(v gjson.Result, depth int, keys map[string]bool) bool {
	if depth > 128 {
		return false
	}
	if v.Type != gjson.JSON {
		return true
	}
	seen := map[string]bool{}
	ok := true
	v.ForEach(func(k, x gjson.Result) bool {
		if k.Type == gjson.String {
			if seen[k.Str] {
				ok = false
				return false
			}
			seen[k.Str] = true
			if keys != nil {
				keys[k.Str] = true
			}
		}
		ok = unique(x, depth+1, keys)
		return ok
	})
	return ok
}

// MessageStats counts decoded UTF-8 bytes, excluding JSON framing and non-user roles.
// Nil means a metric cannot be established; it must not compare as zero or false.
type MessageStats struct {
	endsWithUser        bool
	UserTextBytes       *int `json:"user_text_bytes,omitempty"`
	LastUserTextBytes   *int `json:"last_user_text_bytes,omitempty"`
	LastUserTextBlocks  *int `json:"last_user_text_blocks,omitempty"`
	FirstTurn           bool `json:"first_turn"`
	HasAssistantHistory bool `json:"has_assistant_history"`
}

func userTextSize(content gjson.Result) (int, int, bool) {
	if content.Type == gjson.String {
		return len(content.Str), 1, true
	}
	if !content.IsArray() {
		return 0, 0, false
	}
	size, blocks := 0, 0
	valid := true
	content.ForEach(func(_, b gjson.Result) bool {
		if !b.IsObject() || b.Get("type").Str != "text" {
			valid = false
			return false
		}
		text := b.Get("text")
		if text.Type != gjson.String {
			valid = false
			return false
		}
		size += len(text.Str)
		blocks++
		return true
	})
	return size, blocks, valid && blocks > 0
}

// MessageStats is lazy and shared by all rules for this request.
func (in *Input) MessageStats() *MessageStats {
	if in.inspected || !in.Prepare() {
		return in.stats
	}
	in.inspected = true
	messages := in.doc.Get("messages")
	if !messages.IsArray() {
		return nil
	}
	stats := &MessageStats{}
	count, users, total := 0, 0, 0
	valid, allText := true, true
	messages.ForEach(func(_, m gjson.Result) bool {
		count++
		if !m.IsObject() {
			valid = false
			return false
		}
		role := m.Get("role").Str
		stats.endsWithUser = role == "user"
		switch role {
		case "assistant":
			stats.HasAssistantHistory = true
		case "system", "developer", "tool": // Non-user messages disqualify a single-message first turn.
		case "user":
			users++
			size, blocks, ok := userTextSize(m.Get("content"))
			if !ok {
				allText = false
				stats.LastUserTextBytes = nil
				stats.LastUserTextBlocks = nil
				return true
			}
			total += size
			stats.LastUserTextBytes = &size
			stats.LastUserTextBlocks = &blocks
		default:
			valid = false
			return false
		}
		return true
	})
	if !valid || users == 0 {
		return nil
	}
	stats.FirstTurn = count == 1
	if allText {
		stats.UserTextBytes = &total
	}
	in.stats = stats
	return stats
}

func (s *MessageStats) lookup(field string) (gjson.Result, bool) {
	if s == nil {
		return gjson.Result{}, false
	}
	var count *int
	switch field {
	case "first_turn":
		return gjson.Parse(strconv.FormatBool(s.FirstTurn)), true
	case "has_assistant_history":
		return gjson.Parse(strconv.FormatBool(s.HasAssistantHistory)), true
	case "user_text_bytes":
		count = s.UserTextBytes
	case "last_user_text_bytes":
		count = s.LastUserTextBytes
	case "last_user_text_blocks":
		count = s.LastUserTextBlocks
	}
	if count == nil {
		return gjson.Result{}, false
	}
	return gjson.Parse(strconv.Itoa(*count)), true
}

type Input struct {
	inspected                                bool
	stats                                    *MessageStats
	Model, Path, Protocol, Method, UserAgent string
	Body                                     []byte
	Estimate                                 func() (int, bool)
	parsed, available, counted               bool
	doc                                      gjson.Result
	keys                                     map[string]bool
	Tokens                                   *int `json:"-"`
}

func (in *Input) Prepare() bool {
	if !in.parsed {
		in.parsed = true
		in.doc = gjson.ParseBytes(in.Body)
		in.keys = map[string]bool{}
		in.available = gjson.ValidBytes(in.Body) && in.doc.IsObject() && unique(in.doc, 0, in.keys)
	}
	return in.available
}

func (in *Input) lookup(n *Node) (gjson.Result, bool) {
	switch n.Source {
	case "header":
		return gjson.Result{Type: gjson.String, Str: in.UserAgent}, in.UserAgent != ""
	case "request":
		s := map[string]string{"protocol": in.Protocol, "model": in.Model, "path": in.Path}[n.Field]
		return gjson.Result{Type: gjson.String, Str: s}, s != ""
	case "feature":
		if !in.Prepare() {
			return gjson.Result{}, false
		}
		if n.Field != "input_tokens" {
			return in.MessageStats().lookup(n.Field)
		}
		if !in.counted && in.Estimate != nil {
			in.counted = true
			if count, ok := in.Estimate(); ok && count >= 0 {
				in.Tokens = &count
			}
		}
		if in.Tokens == nil {
			return gjson.Result{}, false
		}
		return gjson.Parse(strconv.Itoa(*in.Tokens)), true
	}
	if !in.Prepare() {
		return gjson.Result{}, false
	}
	if strings.HasSuffix(n.Op, "_recursive") {
		if in.keys[n.Field] {
			return gjson.Parse("true"), true
		}
		return gjson.Result{}, true
	}
	v := in.doc
	for part := range strings.SplitSeq(n.Field, ".") {
		var child gjson.Result
		if v.Type == gjson.JSON {
			v.ForEach(func(k, x gjson.Result) bool {
				if k.String() == part {
					child = x
					return false
				}
				return true
			})
		}
		v = child
		if !v.Exists() {
			break
		}
	}
	return v, true
}

func (n *Node) compare(in *Input) (bool, string) {
	v, ok := in.lookup(n)
	if !ok {
		return false, "unavailable"
	}
	switch n.Op {
	case "exists", "exists_recursive":
		return v.Exists(), "field_missing"
	case "absent", "absent_recursive":
		return !v.Exists(), "field_present"
	}
	if !v.Exists() {
		return false, "field_missing"
	}
	want := gjson.ParseBytes(n.Value)
	op := n.Op
	const failed = "comparison_failed"
	switch n.Type {
	case "string":
		if v.Type == gjson.String {
			switch op {
			case "in":
				for _, item := range want.Array() {
					if item.Str == v.Str {
						return true, ""
					}
				}
				return false, failed
			case "eq", "ne":
				return (v.Str == want.Str) == (op == "eq"), failed
			case "contains", "not_contains":
				return strings.Contains(v.Str, want.Str) == (op == "contains"), failed
			case "regex":
				return n.pattern.MatchString(v.Str), failed
			}
		}
	case "boolean":
		if v.Type == gjson.True || v.Type == gjson.False {
			return (v.Type == want.Type) == (op == "eq"), failed
		}
	default:
		if n.Type == "array" || n.Type == "object" {
			if n.Type == "array" && !v.IsArray() || n.Type == "object" && !v.IsObject() {
				return false, "type_mismatch"
			}
			size := 0
			v.ForEach(func(_, _ gjson.Result) bool { size++; return true })
			if op == "empty" || op == "not_empty" {
				return (size == 0) == (op == "empty"), failed
			}
			v = gjson.Parse(strconv.Itoa(size))
			op = strings.TrimPrefix(op, "len_")
		}
		a, valid := number(v)
		b, _ := number(want)
		if valid && (n.Type != "integer" || a.IsInteger()) {
			cmp := a.Cmp(b)
			switch op {
			case "eq":
				return cmp == 0, failed
			case "ne":
				return cmp != 0, failed
			case "gt":
				return cmp > 0, failed
			case "lt":
				return cmp < 0, failed
			case "gte":
				return cmp >= 0, failed
			case "lte":
				return cmp <= 0, failed
			}
		}
	}
	return false, "type_mismatch"
}

type Step struct {
	Path   string `json:"path"`
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
}

func (n *Node) markSkipped(path string, steps *[]Step) {
	*steps = append(*steps, Step{path, "skipped", "short_circuit"})
	for i := range n.Children {
		n.Children[i].markSkipped(path+"."+strconv.Itoa(i), steps)
	}
}

// FirstTurnOnly reports a mandatory, top-level entry gate. A standalone
// length limit or a first_turn predicate inside an alternative stays binding.
func (n *Node) FirstTurnOnly() bool {
	if n.Op != "all" {
		return false
	}
	for i := range n.Children {
		if n.Children[i].isFirstTurnGate() {
			return true
		}
	}
	return false
}

func (n *Node) isFirstTurnGate() bool {
	return n.Source == "feature" && n.Field == "first_turn" && n.Op == "eq" && gjson.ParseBytes(n.Value).Type == gjson.True
}

// ClaudeConversation returns only validated, non-streaming messages ending in a user turn.
func (in *Input) ClaudeConversation() gjson.Result {
	if in.Protocol != "claude_messages" || !in.Prepare() {
		return gjson.Result{}
	}
	if stream := in.doc.Get("stream"); stream.Exists() && stream.Type != gjson.False {
		return gjson.Result{}
	}
	if stats := in.MessageStats(); stats == nil || !stats.endsWithUser {
		return gjson.Result{}
	}
	return in.doc.Get("messages")
}

func (n *Node) EvaluateForChannel(in *Input, preferred bool, steps *[]Step) bool {
	continuation := preferred && n.FirstTurnOnly() && in.ClaudeConversation().Exists() && in.MessageStats().HasAssistantHistory
	return n.evaluate(in, "root", steps, continuation)
}

func (n *Node) Evaluate(in *Input, path string, steps *[]Step) bool {
	return n.evaluate(in, path, steps, false)
}

func (n *Node) evaluate(in *Input, path string, steps *[]Step, continuation bool) bool {
	idx := len(*steps)
	*steps = append(*steps, Step{Path: path})
	var ok bool
	var reason string
	if len(n.Children) == 0 {
		ok, reason = n.compare(in)
	} else {
		all := n.Op == "all"
		ok = all
		for i := range n.Children {
			p := path + "." + strconv.Itoa(i)
			if ok != all {
				n.Children[i].markSkipped(p, steps)
				continue
			}
			child := &n.Children[i]
			if continuation && (child.isFirstTurnGate() || (child.Source == "feature" && child.Field == "last_user_text_bytes" && (child.Op == "lte" || child.Op == "lt"))) {
				*steps = append(*steps, Step{Path: p, Result: "skipped", Reason: "affinity_continuation"})
				continue
			}
			ok = child.Evaluate(in, p, steps)
		}
	}
	if ok {
		(*steps)[idx].Result = "matched"
	} else {
		(*steps)[idx].Result = "excluded"
		(*steps)[idx].Reason = reason
	}
	return ok
}
