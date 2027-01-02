package service

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/requestmatch"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPinnedTaskPluginChannelTypesUsesPinnedGenerationIndex(t *testing.T) {
	registry := jsplugin.NewRegistry()
	plugin, err := registry.Register(channelSelectTaskPluginSource("legacy-select", constant.ChannelTypeKling), jsplugin.Options{})
	require.NoError(t, err)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     plugin,
	})

	types, keys := pinnedTaskPluginIdentities(c, "legacy-select")
	assert.Equal(t, []int{constant.ChannelTypeKling}, types)
	assert.Equal(t, []string{"legacy-select"}, keys)
	types, keys = pinnedTaskPluginIdentities(c, "another-plugin")
	assert.Empty(t, types)
	assert.Empty(t, keys)
	types, keys = pinnedTaskPluginIdentities(nil, "legacy-select")
	assert.Empty(t, types)
	assert.Empty(t, keys)
}

func TestPinnedTaskPluginChannelTypesLeavesGenericChannelsKeyed(t *testing.T) {
	registry := jsplugin.NewRegistry()
	plugin, err := registry.Register(channelSelectTaskPluginSource("generic-select", constant.ChannelTypeTaskPlugin), jsplugin.Options{})
	require.NoError(t, err)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     plugin,
	})

	types, keys := pinnedTaskPluginIdentities(c, "generic-select")
	assert.Empty(t, types)
	assert.Equal(t, []string{"generic-select"}, keys)
}

func TestPinnedTaskPluginChannelTypesIncludesSharedEndpointProviders(t *testing.T) {
	registry := jsplugin.NewRegistry()
	_, err := registry.Register(channelSelectEndpointPluginSource("gemini-select", constant.ChannelTypeGemini), jsplugin.Options{})
	require.NoError(t, err)
	_, err = registry.Register(channelSelectEndpointPluginSource("vertex-select", constant.ChannelTypeVertexAi), jsplugin.Options{})
	require.NoError(t, err)
	candidates := registry.Generation().LookupEndpointCandidates("POST", "/v1/responses", "task-model")
	require.Len(t, candidates, 2)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     candidates[0].Plugin,
	})
	c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{
		Generation: registry.Generation(),
		Plugin:     candidates[0].Plugin,
		Protocol:   candidates[0].Protocol,
		Operation:  candidates[0].Operation,
		Model:      "task-model",
		Candidates: candidates,
	})

	AppendTaskPluginIdentityFilter(c, candidates[0].Plugin.Meta.Key)
	filters := GetChannelConstraints(c).Filters
	require.Len(t, filters, 1)
	assert.Equal(t, []int{constant.ChannelTypeGemini, constant.ChannelTypeVertexAi}, filters[0].TaskPluginChannelTypes)
	assert.Equal(t, []string{"gemini-select", "vertex-select"}, filters[0].TaskPluginKeys)
}

func channelSelectTaskPluginSource(key string, channelType int) string {
	return fmt.Sprintf(`
export const meta = {
  apiVersion: 1,
  key: %q,
  name: %q,
  version: "1.0.0",
  author: {name: "Test"},
  %s
  models: ["task-model"],
  fetchMode: "per_task",
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {taskId: "task"}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {status: "SUCCESS"}; }
`, key, key, channelSelectChannelTypesField(channelType))
}

func channelSelectEndpointPluginSource(key string, channelType int) string {
	return fmt.Sprintf(`
export const meta = {
  apiVersion: 1,
  key: %q,
  name: %q,
  version: "1.0.0",
  author: {name: "Test"},
  %s
  models: ["task-model"],
  fetchMode: "per_task",
  protocols: [{name: "openai_responses", supports: ["stream", "sync", "background"]}],
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {taskId: "task"}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {status: "SUCCESS"}; }
export const protocols = {openai_responses: {
  decodeRequest: function(ctx) { return {kind: "submit", model: "task-model", requestBody: ctx.body.value}; },
  renderEvents: function() { return {events: [], state: null, done: false}; },
  renderFinal: function() { return {output: []}; },
}};
`, key, key, channelSelectChannelTypesField(channelType))
}

func channelSelectChannelTypesField(channelType int) string {
	if channelType <= 0 || channelType == constant.ChannelTypeTaskPlugin {
		return ""
	}
	return fmt.Sprintf("channelTypes: [%d],", channelType)
}

func TestPinnedTaskPluginChannelTypesIncludesCompatibleTypes(t *testing.T) {
	registry := jsplugin.NewRegistry()
	plugin, err := registry.Register(channelSelectCompatiblePluginSource("sora-select", constant.ChannelTypeSora, constant.ChannelTypeOpenAI), jsplugin.Options{})
	require.NoError(t, err)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     plugin,
	})

	types, keys := pinnedTaskPluginIdentities(c, "sora-select")
	assert.Equal(t, []int{constant.ChannelTypeSora, constant.ChannelTypeOpenAI}, types)
	assert.Equal(t, []string{"sora-select"}, keys)
}

func channelSelectCompatiblePluginSource(key string, channelType, compatibleType int) string {
	return fmt.Sprintf(`
export const meta = {
  apiVersion: 1,
  key: %q,
  name: %q,
  version: "1.0.0",
  author: {name: "Test"},
  channelTypes: [%d, %d],
  models: ["task-model"],
  fetchMode: "per_task",
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {taskId: "task"}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {status: "SUCCESS"}; }
`, key, key, channelType, compatibleType)
}

func TestSharedType61IdentityFilterContainsAllCandidateKeys(t *testing.T) {
	registry := jsplugin.NewRegistry()
	for _, key := range []string{"alpha", "beta"} {
		_, err := registry.Register(channelSelectEndpointPluginSource(key, 0), jsplugin.Options{})
		require.NoError(t, err)
	}
	generation := registry.Generation()
	candidates := generation.LookupEndpointCandidates("POST", "/v1/responses", "task-model")
	require.Len(t, candidates, 2)
	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{Generation: generation, Plugin: candidates[0].Plugin, Candidates: candidates})
	AppendTaskPluginIdentityFilter(c, "alpha")
	filters := GetChannelConstraints(c).Filters
	require.Len(t, filters, 1)
	assert.Equal(t, "alpha", filters[0].TaskPluginKey)
	assert.Equal(t, []string{"alpha", "beta"}, filters[0].TaskPluginKeys)
	assert.Empty(t, filters[0].TaskPluginChannelTypes)
}

func TestSharedNativeRouteIdentityFilterContainsAllCandidateKeys(t *testing.T) {
	registry := jsplugin.NewRegistry()
	for _, key := range []string{"route-alpha", "route-beta"} {
		_, err := registry.Register(fmt.Sprintf(`
export const meta = {apiVersion: 1, key: %q, name: %q, version: "1.0.0", author: {name: "Test"}, models: ["task-model"], fetchMode: "per_task",
	routes: [{method: "POST", path: "/probe/v1/jobs", type: "submit", decode: "decode", render: "render"}]};
export const native = {decode() { return {}; }, render() { return {}; }};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {}; }
`, key, key), jsplugin.Options{})
		require.NoError(t, err)
	}
	generation := registry.Generation()
	candidates := generation.LookupDeclaredRoutes("POST", "/probe/v1/jobs")
	require.Len(t, candidates, 2)
	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedRoute, jsplugin.PinnedRoute{Generation: generation, Plugin: candidates[0].Plugin, Route: candidates[0].Route, Candidates: candidates})
	AppendTaskPluginIdentityFilter(c, "route-alpha")
	filters := GetChannelConstraints(c).Filters
	require.Len(t, filters, 1)
	assert.Equal(t, "route-alpha", filters[0].TaskPluginKey)
	assert.Equal(t, []string{"route-alpha", "route-beta"}, filters[0].TaskPluginKeys)
}

func TestRequestMatchingUserAgentRegex(t *testing.T) {
	const raw = `{"version":2,"enabled":true,"scope":{"mode":"all"},"root":{"op":"all","children":[{"source":"header","field":"User-Agent","type":"string","op":"regex","value":"^client-[0-9]+$"}]}}`
	rule, err := requestmatch.Decode([]byte(raw))
	require.NoError(t, err)
	for _, tc := range []struct{ agent, want string }{
		{"client-12", "matched"}, {"client-dev", "excluded"}, {"", "excluded"},
	} {
		in := NewMatchingInput("opus", "/v1/messages", "", []byte(`{}`))
		in.UserAgent = tc.agent
		var steps []requestmatch.Step
		assert.Equal(t, tc.want, rule.Decide(in, false, &steps), tc.agent)
	}
	for _, tc := range []struct{ from, to string }{
		{`"version":2`, `"version":1`}, {"User-Agent", "Authorization"}, {"regex", "contains"},
		{"^client-[0-9]+$", "["}, {"^client-[0-9]+$", ""}, {"^client-[0-9]+$", strings.Repeat("a", 513)},
	} {
		_, err := requestmatch.Decode([]byte(strings.Replace(raw, tc.from, tc.to, 1)))
		assert.ErrorIs(t, err, requestmatch.ErrInvalid, tc.to)
	}
}

func TestRequestMatchingAWSBFirstTurn(t *testing.T) {
	tree, err := os.ReadFile("../web/src/features/channels/lib/awsb-first-turn.json")
	require.NoError(t, err)
	rule, err := requestmatch.Decode(tree)
	require.NoError(t, err)
	const base = `{"stream":false,"max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"hi"}]}`
	for _, tc := range []struct {
		name, from, to string
		want           bool
	}{
		{"baseline", `"hi"`, `"hi"`, true},
		{"invalid stream", `"stream":false`, `"stream":"false"`, false},
		{"stream", `"stream":false`, `"stream":true`, false},
		{"no stream", `"stream":false,`, "", false},
		{"intermediate limit", "4096", "6144", true},
		{"over limit", "4096", "8193", false},
		{"string limit", "4096", `"4096"`, false},
		{"mixed 2047", `"hi"`, `"` + strings.Repeat("中", 682) + "x" + `"`, true},
		{"mixed 2049", `"hi"`, `"` + strings.Repeat("中", 683) + `"`, false},
		{"escaped 2048", `"hi"`, `"` + strings.Repeat(`\u4e2d`, 682) + "xy" + `"`, false},
		{"emoji 2049", `"hi"`, `"` + strings.Repeat("🙂", 512) + "x" + `"`, false},
		{"one block", `"hi"`, `[{"type":"text","text":"hi"}]`, false},
		{"two blocks", `"hi"`, `[{"type":"text","text":"h"},{"type":"text","text":"i"}]`, false},
		{"mixed content", `"hi"`, `[{"type":"text","text":"hi"},{"type":"image"}]`, false},
		{"cache", `"hi"`, `[{"type":"text","text":"hi","cache_control":{}}]`, false},
		{"empty tools", `"stream"`, `"tools":[],"stream"`, true},
		{"null tools", `"stream"`, `"tools":null,"stream"`, false},
		{"tools", `"stream"`, `"tools":[{}],"stream"`, false},
		{"system", `"stream"`, `"system":"a","stream"`, false},
		{"metadata", `"stream"`, `"metadata":{"user_id":"u"},"stream"`, true},
		{"extra metadata", `"stream"`, `"metadata":{"user_id":"u","extra":1},"stream"`, false},
		{"combined", `"stream"`, `"tools":[],"metadata":{"user_id":"u"},"stream"`, false},
		{"one tool", `"stream"`, `"tools":[{"name":"t"}],"tool_choice":{"type":"auto"},"stream"`, true},
		{"forced", `"stream"`, `"tools":[{"name":"t"}],"tool_choice":{"type":"any"},"stream"`, false},
		{"empty", `"hi"`, `""`, false},
		{"recursive null", `"role"`, `"cache_control":null,"role"`, false},
		{"history", `"messages":[`, `"messages":[{"role":"user","content":"first"},{"role":"assistant","content":"reply"},`, false},
		{"invalid text", `"hi"`, `null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, 1, strings.Count(base, tc.from))
			body := strings.Replace(base, tc.from, tc.to, 1)
			in := NewMatchingInput("claude-sonnet-4-6", "/v1/messages", "", []byte(body))
			var steps []requestmatch.Step
			in.Method = "POST"
			in.UserAgent = "python-requests/2.32.5"
			assert.Equal(t, tc.want, rule.Decide(in, false, &steps) == "matched")
			assert.Nil(t, in.Tokens)
		})
	}
	const adaptive = `{"stream":false,"max_tokens":8192,"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"high"},"messages":[{"role":"user","content":"hi"}]}`
	for _, tc := range []struct {
		size              int
		ua, model, method string
		bound             bool
		want              string
	}{
		{133, "claude-history-check/1.0", "claude-opus-5", "POST", false, "matched"}, {134, "claude-history-check/1.0", "claude-opus-5", "POST", false, "excluded"}, {1, "", "claude-opus-5", "POST", false, "excluded"}, {1, "other", "claude-opus-5", "POST", true, "skipped"}, {1, "python-requests/2.32.5", "claude-sonnet-4-6", "POST", false, "excluded"}, {1, "", "other", "GET", false, "not_applicable"},
	} {
		in := NewMatchingInput(tc.model, "/v1/messages", "", []byte(strings.Replace(adaptive, `"hi"`, `"`+strings.Repeat("x", tc.size)+`"`, 1)))
		in.Method = tc.method
		in.UserAgent = tc.ua
		var steps []requestmatch.Step
		assert.Equal(t, tc.want, rule.Decide(in, tc.bound, &steps))
	}
}

func TestRequestMatchingBoundTarget(t *testing.T) {
	const rule = `{"version":2,"skip_when_bound":true,"enabled":true,"scope":{"mode":"all","method":"POST","path":"/v1/messages"},"root":{"op":"all","children":[{"source":"header","field":"user-agent","type":"string","op":"eq","value":"allowed"}]}}`
	for _, tc := range []struct {
		label        string
		pinned, skip bool
		preferred    int
		agents       []string
		want         string
	}{
		{"preferred", false, true, 1, nil, "skipped"}, {"pinned", true, true, 0, nil, "skipped"}, {"other", false, true, 2, nil, "excluded"}, {"disabled", false, false, 1, nil, "excluded"}, {"ambiguous", false, true, 0, []string{"allowed", "allowed"}, "excluded"}, {"exact", false, true, 0, []string{"allowed"}, "matched"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			c.Request.Header["user-agent"] = tc.agents
			r := requestRoute{groups: map[string][]routeCandidate{}, preferred: tc.preferred, pinned: tc.pinned}
			raw := rule
			if !tc.skip {
				raw = strings.Replace(raw, `"skip_when_bound":true`, `"skip_when_bound":false`, 1)
			}
			ch := &model.Channel{Id: 1, Setting: common.GetPointer(`{"request_matching":` + raw + `}`)}
			r.add(c, "default", "model", ch)
			require.Len(t, r.decisions, 1)
			assert.Equal(t, tc.want, r.decisions[0].Result)
			if tc.want == "excluded" {
				assert.Empty(t, r.groups["default"])
				return
			}
			require.Len(t, r.groups["default"], 1)
			assert.Equal(t, tc.want == "matched", r.groups["default"][0].matched)
		})
	}
	for _, bad := range []string{strings.Replace(rule, "user-agent", "Authorization", 1), strings.Replace(rule, `"all","method"`, `"all","unknown":true,"method"`, 1), strings.Replace(rule, `"allowed"`, `false`, 1), strings.Replace(rule, `"skip_when_bound":true`, `"skip_when_bound":null`, 1)} {
		_, err := requestmatch.Decode([]byte(bad))
		require.Error(t, err)
	}
}

func TestRequestMatchingAWSBSelection(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	tree, err := os.ReadFile("../web/src/features/channels/lib/awsb-first-turn.json")
	require.NoError(t, err)
	const name = "claude-sonnet-4-6"
	for _, id := range []int{1, 2} {
		ch := &model.Channel{Id: id, Name: fmt.Sprint(id), Type: 1, Key: "fixture", Group: "default", Models: name, Status: common.ChannelStatusEnabled, Priority: common.GetPointer(int64(10))}
		if id == 2 {
			ch.Setting = common.GetPointer(`{"request_matching":` + string(tree) + "}")
		}
		require.NoError(t, db.Create(ch).Error)
		require.NoError(t, db.Create(&model.Ability{Group: "default", Model: name, ChannelId: id, Enabled: true, Priority: ch.Priority}).Error)
	}
	model.InitChannelCache()
	for _, cache := range []bool{false, true} {
		common.MemoryCacheEnabled = cache
		for _, tc := range []struct {
			label  string
			agents []string
			stream bool
			size   int
			want   []int
		}{
			{"non-stream", []string{"python-requests/2.32.5"}, false, 2047, []int{2, 1}},
			{"non-stream too long", []string{"python-requests/2.32.5"}, false, 2048, []int{1}},
			{"stream", []string{"claude-cli/2.1.0"}, true, 2047, []int{2, 1}},
			{"stream too long", []string{"claude-cli/2.1.0"}, true, 2048, []int{1}},
			{"stream shared UA", []string{"claude-history-check/1.0"}, true, 2, []int{2, 1}},
			{"stream unanchored UA", []string{"other-claude-cli/1"}, true, 2, []int{1}},
			{"stream duplicate UA", []string{"claude-cli/1", "claude-cli/2"}, true, 2, []int{1}},
			{"stream missing UA", nil, true, 2, []int{1}},
			{"non-stream rejects prefix", []string{"claude-cli/2.1.0"}, false, 2, []int{1}},
		} {
			t.Run(fmt.Sprintf("cache=%t/%s", cache, tc.label), func(t *testing.T) {
				body := fmt.Sprintf(`{"model":"%s","max_tokens":4096,"stream":%t,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"%s"}]}`, name, tc.stream, strings.Repeat("x", tc.size))
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
				for _, agent := range tc.agents {
					c.Request.Header.Add("User-Agent", agent)
				}
				c.Request.Header.Set("Content-Type", "application/json")
				param := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: name}
				ch, _, selErr := SelectChannelForRequest(c, name, param)
				require.Nil(t, selErr)
				for _, id := range tc.want {
					require.NotNil(t, ch)
					require.Equal(t, id, ch.Id)
					AppendUsedChannel(c, ch.Id)
					param.IncreaseRetry()
					var retryErr error
					ch, _, retryErr = CacheGetRandomSatisfiedChannel(param)
					require.NoError(t, retryErr)
				}
				assert.Nil(t, ch)
			})
		}
	}
}

func TestRequestMatchingUserHistory(t *testing.T) {
	const raw = `{"version":1,"enabled":true,"scope":{"mode":"all"},"root":{"op":"all","children":[{"source":"feature","field":"first_turn","type":"boolean","op":"eq","value":false},{"source":"feature","field":"has_assistant_history","type":"boolean","op":"eq","value":true},{"source":"feature","field":"user_text_bytes","type":"integer","op":"eq","value":8},{"source":"feature","field":"last_user_text_bytes","type":"integer","op":"eq","value":5},{"source":"feature","field":"last_user_text_blocks","type":"integer","op":"eq","value":2}]}}`
	rule, err := requestmatch.Decode([]byte(raw))
	require.NoError(t, err)
	const body = `{"messages":[{"role":"user","content":"中"},{"role":"assistant","content":"excluded from total"},{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"🙂"}]}]}`
	for _, tc := range []struct {
		body string
		want bool
	}{{body, true}, {strings.Replace(body, `"中"`, `[{"type":"image"}]`, 1), false}, {`{"messages":[]}`, false}, {`{}`, false}} {
		in := &requestmatch.Input{Body: []byte(tc.body)}
		var steps []requestmatch.Step
		assert.Equal(t, tc.want, rule.Root.Evaluate(in, "root", &steps))
		if tc.want {
			assert.Equal(t, 8, *in.MessageStats().UserTextBytes)
		}
	}
	_, err = requestmatch.Decode([]byte(strings.Replace(raw, "first_turn", "unknown", 1)))
	require.Error(t, err)
}

func TestRequestMatchingConditions(t *testing.T) {
	const raw = `{"version":1,"enabled":true,"scope":{"mode":"selected","models":["opus"]},"root":{"op":"all","children":[{"source":"body","field":"stream","type":"boolean","op":"eq","value":false},{"source":"body","field":"max_tokens","type":"number","op":"gte","value":1024},{"op":"any","children":[{"source":"body","field":"thinking.type","type":"string","op":"eq","value":"enabled"},{"source":"body","field":"thinking.display","type":"string","op":"eq","value":"summarized"}]},{"source":"body","field":"tools","op":"absent"},{"source":"body","field":"cache_control","op":"absent_recursive"},{"source":"body","field":"messages.0.role","type":"string","op":"ne","value":"assistant"},{"source":"feature","field":"input_tokens","type":"integer","op":"lte","value":78}]}}`
	r, err := requestmatch.Decode([]byte(raw))
	require.NoError(t, err)
	assert.True(t, r.Applies("opus"))
	assert.False(t, r.Applies("other"))
	const body = `{"stream":false,"max_tokens":1024,"thinking":{"type":"enabled"},"messages":[{"role":"user","content":"cache_control"}]}`
	for _, tc := range []struct {
		before, after string
		count         int
		want          bool
		calls         int
	}{
		{"false", "false", 78, true, 1}, {"false", "true", 78, false, 0}, {"false", `"false"`, 78, false, 0}, {"false", `true,"stream":false`, 78, false, 0}, {"1024", "1023", 78, false, 0}, {"1024", `1024,"tools":null`, 78, false, 0}, {"1024", `1024,"tools":[]`, 78, false, 0}, {`"type":"enabled"`, `"display":"summarized"`, 77, true, 1}, {`"role"`, `"other"`, 78, false, 0}, {`"content"`, `"cache_control"`, 78, false, 0}, {"1024", "1025", 79, false, 1}, {"1024", "1025", -1, false, 1},
	} {
		calls := 0
		in := &requestmatch.Input{Body: []byte(strings.Replace(body, tc.before, tc.after, 1)), Estimate: func() (int, bool) { calls++; return tc.count, tc.count >= 0 }}
		for range 2 {
			var steps []requestmatch.Step
			assert.Equal(t, tc.want, r.Root.Evaluate(in, "root", &steps), tc.after)
		}
		assert.Equal(t, tc.calls, calls, tc.after)
	}
	for _, bad := range []string{`{}`, strings.Replace(raw, `"version":1`, `"version":3`, 1), strings.Replace(raw, `"gte"`, `"bad"`, 1), strings.Replace(raw, `["opus"]`, `[]`, 1)} {
		_, err = requestmatch.Decode([]byte(bad))
		require.Error(t, err)
	}
	original := `{"request_matching":` + raw + `}`
	next := `{"force_format":true}`
	require.NoError(t, model.PreserveRequestMatching(&original, &next))
	assert.JSONEq(t, `{"force_format":true,"request_matching":`+raw+`}`, next)
}

func TestRequestMatchingSelection(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	var version string
	require.NoError(t, db.Raw("SELECT sqlite_version()").Scan(&version).Error)
	t.Log("SQLite", version)
	special := `{"request_matching":{"version":1,"enabled":true,"scope":{"mode":"all"},"root":{"op":"all","children":[{"source":"body","field":"stream","type":"boolean","op":"eq","value":false}]}}}`
	for i, p := range []int64{10, 10, 10, 5, 5, 20} {
		ch := &model.Channel{Id: i + 1, Name: fmt.Sprint(i + 1), Type: 1, Key: "fixture", Group: "default", Models: "opus", Status: common.ChannelStatusEnabled, Priority: common.GetPointer(p)}
		if i == 1 || i == 2 || i == 4 {
			ch.Setting = &special
		}
		if i == 5 {
			ch.Setting = common.GetPointer(`{"request_matching":{"version":9}}`)
		}
		require.NoError(t, db.Create(ch).Error)
		require.NoError(t, db.Create(&model.Ability{Group: "default", Model: "opus", ChannelId: i + 1, Enabled: true, Priority: ch.Priority}).Error)
	}
	model.InitChannelCache()
	for _, cache := range []bool{false, true} {
		common.MemoryCacheEnabled = cache
		for _, stream := range []bool{false, true} {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/messages", strings.NewReader(fmt.Sprintf(`{"model":"opus","stream":%t}`, stream)))
			c.Request.Header.Set("Content-Type", "application/json")
			param := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "opus"}
			ch, _, selErr := SelectChannelForRequest(c, "opus", param)
			require.Nil(t, selErr)
			require.NotNil(t, ch)
			var ids []int
			for ch != nil {
				ids = append(ids, ch.Id)
				require.LessOrEqual(t, len(ids), 5)
				AppendUsedChannel(c, ch.Id)
				param.IncreaseRetry()
				var err error
				ch, _, err = CacheGetRandomSatisfiedChannel(param)
				require.NoError(t, err)
			}
			if stream {
				assert.Equal(t, []int{1, 4}, ids)
			} else {
				require.Len(t, ids, 5)
				assert.ElementsMatch(t, []int{2, 3}, ids[:2])
				assert.Equal(t, []int{1, 5, 4}, ids[2:])
			}
		}
	}
}

func TestRequestMatchingLocalEstimate(t *testing.T) {
	in := NewMatchingInput("claude-opus", "/v1/messages", "", []byte(`{"model":"claude-opus","messages":[{"role":"user","content":"hello world"}]}`))
	require.True(t, in.Prepare())
	n, ok := in.Estimate()
	require.True(t, ok)
	assert.Positive(t, n)
	media := NewMatchingInput("claude-opus", "/v1/messages", "", []byte(`{"model":"claude-opus","messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://example.invalid/image"}}]}]}`))
	_, ok = media.Estimate()
	assert.False(t, ok)
}

func TestRequestMatchingScopeChangeAndShortCircuit(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	common.MemoryCacheEnabled = false
	raw := `{"request_matching":{"version":1,"enabled":true,"scope":{"mode":"all"},"root":{"op":"all","children":[{"source":"body","field":"stream","type":"boolean","op":"eq","value":false},{"op":"any","children":[{"source":"feature","field":"input_tokens","type":"integer","op":"lte","value":1024}]}]}}}`
	ch := &model.Channel{Id: 1, Name: "special", Type: 1, Key: "fixture", Group: "second", Models: "opus", Status: common.ChannelStatusEnabled, Setting: &raw}
	require.NoError(t, db.Create(ch).Error)
	require.NoError(t, db.Create(&model.Ability{Group: "second", Model: "opus", ChannelId: 1, Enabled: true}).Error)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"opus","stream":true,"prompt":"do-not-log"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	param := &RetryParam{Ctx: c, TokenGroup: "first", ModelName: "opus"}
	require.NoError(t, prepareRoute(c, param.ModelName, param.TokenGroup, 0))
	param.TokenGroup = "second"
	selected, _, err := CacheGetRandomSatisfiedChannel(param)
	require.NoError(t, err)
	require.Nil(t, selected)
	route := currentRoute(c)
	require.NotNil(t, route)
	require.Len(t, route.decisions, 1)
	steps := route.decisions[0].Steps
	require.Len(t, steps, 4)
	assert.Equal(t, "skipped", steps[3].Result)
	data, err := common.Marshal(route.decisions)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "do-not-log")
	param.ModelName = "different"
	_, _, err = CacheGetRandomSatisfiedChannel(param)
	require.Error(t, err)
}

func TestRequestMatchingNonStreamContinuationAffinity(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	affinity := operation_setting.GetChannelAffinitySetting()
	saved := *affinity
	t.Cleanup(func() { *affinity = saved })
	*affinity = operation_setting.ChannelAffinitySetting{
		Enabled: true, DefaultTTLSeconds: 60, MaxEntries: 100,
		Rules: []operation_setting.ChannelAffinityRule{{
			ModelRegex: []string{"^claude-.*$"}, PathRegex: []string{"/v1/messages"}, Name: "continuation", SessionMode: "strict", IncludeUsingGroup: true, IncludeModelName: true,
			KeySources: []operation_setting.ChannelAffinityKeySource{{Type: "gjson", Path: "metadata.user_id"}},
		}},
	}
	const name = "claude-opus-5-6"
	const setting = `{"request_matching":{"version":1,"enabled":true,"scope":{"mode":"all"},"root":{"op":"all","children":[{"source":"request","field":"protocol","type":"string","op":"eq","value":"claude_messages"},{"op":"any","children":[{"source":"body","field":"stream","type":"boolean","op":"eq","value":false},{"source":"body","field":"stream","op":"absent"}]},{"source":"feature","field":"first_turn","type":"boolean","op":"eq","value":true},{"source":"feature","field":"last_user_text_bytes","type":"integer","op":"lte","value":2048}]}}}`
	for _, id := range []int{2, 4} {
		ch := &model.Channel{Id: id, Name: fmt.Sprint(id), Type: constant.ChannelTypeAnthropic, Key: "fixture", Group: "default", Models: name, Status: common.ChannelStatusEnabled, Priority: common.GetPointer(int64(0))}
		if id == 4 {
			ch.Setting = common.GetPointer(setting)
		}
		require.NoError(t, db.Create(ch).Error)
		require.NoError(t, db.Create(&model.Ability{Group: "default", Model: name, ChannelId: id, Enabled: true, Priority: ch.Priority}).Error)
	}
	model.InitChannelCache()
	const first = `{"role":"user","content":"Count subsets summing to 37."}`
	const history = first + `,{"role":"assistant","content":[{"type":"thinking","thinking":"work","signature":"fixture"},{"type":"text","text":"3"}]},{"role":"user","content":"Now repeat for a sum of 35. Give only the count."}`
	userID := 701
	tokenID := 45
	selectFor := func(messages, extra string) (*gin.Context, int) {
		t.Helper()
		body := `{"model":"` + name + `","thinking":{"type":"adaptive","display":"summarized"},"max_tokens":4096,` + extra + `"messages":[` + messages + `]}`
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		common.SetContextKey(c, constant.ContextKeyUserId, userID)
		common.SetContextKey(c, constant.ContextKeyTokenId, tokenID)
		ch, _, err := SelectChannelForRequest(c, name, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: name})
		require.Nil(t, err)
		require.NotNil(t, ch)
		return c, ch.Id
	}
	const session = `"metadata":{"user_id":"test-nonstream-continuation"},`
	c, id := selectFor(first, session+`"stream":false,`)
	require.Equal(t, 4, id)
	RecordChannelAffinity(c, id)
	t.Cleanup(func() { ClearCurrentChannelAffinityCache(c) })
	preferred, found := GetPreferredChannelByAffinity(c, name, "default")
	require.True(t, found)
	require.Equal(t, 4, preferred)
	for _, mode := range []string{"strict", "prefer"} {
		affinity.Rules[0].SessionMode = mode
		for _, extra := range []string{session + `"stream":false,`, session} {
			_, got := selectFor(history, extra)
			assert.Equal(t, 4, got, mode)
		}
	}
	_, got := selectFor(history, session+`"stream":true,`)
	assert.Equal(t, 2, got)
	_, got = selectFor(history, `"stream":false,`)
	assert.Equal(t, 2, got)
	long := strings.Replace(history, "Now repeat", strings.Repeat("x", 2049), 1)
	_, got = selectFor(long, session)
	assert.Equal(t, 4, got, "the length limit is for new conversations")
	_, got = selectFor(`{"role":"user","content":"`+strings.Repeat("x", 2049)+`"}`, session)
	assert.Equal(t, 2, got, "long first turns still use the fallback")
	RecordChannelAffinity(c, 2)
	_, got = selectFor(history, session)
	assert.Equal(t, 2, got)

	const reply = `{"content":[{"thinking":"work","signature":"fixture","type":"thinking"},{"text":"3","type":"text"}]}`
	firstCtx, firstID := selectFor(first, `"stream":false,`)
	require.Equal(t, 4, firstID)
	common.SetContextKey(firstCtx, constant.ContextKeyChannelId, firstID)
	RecordClaudeConversation(firstCtx, []byte(reply))
	next, id := selectFor(long, `"system":"different","tools":[],`)
	require.Equal(t, 4, id, "signed history without metadata must survive immediate follow-up")
	assert.Equal(t, "stop", DecideRelayRetry(next, types.NewErrorWithStatusCode(fmt.Errorf("busy"), types.ErrorCodeBadResponseStatusCode, 503), 1).Action)
	_, id = selectFor(history, session)
	assert.Equal(t, 4, id, "exact history outranks conflicting metadata")
	_, id = selectFor(history, `"stream":true,`)
	assert.Equal(t, 2, id)
	_, id = selectFor(strings.Replace(history, "fixture", "changed", 1), "")
	assert.Equal(t, 2, id)
	userID++
	_, id = selectFor(history, "")
	assert.Equal(t, 2, id, "history must not cross users")
	userID--
	tokenID++
	_, id = selectFor(history, "")
	assert.Equal(t, 2, id, "history must not cross tokens")
	tokenID--
	common.SetContextKey(next, constant.ContextKeyChannelId, 4)
	RecordClaudeConversation(next, []byte(`{"content":[{"type":"text","text":"four"}]}`))
	_, id = selectFor(long+`,{"role":"assistant","content":"four"},{"role":"user","content":"again"}`, "")
	assert.Equal(t, 4, id, "a text-only third turn can use the string shorthand")
	const other = `{"role":"user","content":"fallback example"}`
	retryCtx, _ := selectFor(other, "")
	fallback, _, err := CacheGetRandomSatisfiedChannel(&RetryParam{Ctx: retryCtx, TokenGroup: "default", ModelName: name, Retry: common.GetPointer(1)})
	require.NoError(t, err)
	require.NotNil(t, fallback)
	require.Equal(t, 2, fallback.Id)
	common.SetContextKey(retryCtx, constant.ContextKeyChannelId, fallback.Id)
	RecordClaudeConversation(retryCtx, []byte(`{"content":[{"type":"text","text":"ok"}]}`))
	RecordChannelAffinity(c, 4)
	_, id = selectFor(other+`,{"role":"assistant","content":"ok"},{"role":"user","content":"next"}`, session)
	assert.Equal(t, 2, id, "record the successful retry channel, not the first attempt")

	const instant = `"metadata":{"user_id":"test-immediate-nonstream"},`
	immediate, firstID := selectFor(first, instant)
	common.SetContextKey(immediate, constant.ContextKeyChannelId, firstID)
	RecordClaudeConversation(immediate, []byte(`{"content":[{"type":"text","text":"instant"}]}`))
	_, id = selectFor(strings.Replace(history, "fixture", "different", 1), instant)
	assert.Equal(t, 4, id, "metadata is available before middleware returns")
	require.Positive(t, ClearChannelAffinityCacheAll())
	_, id = selectFor(history, "")
	assert.Equal(t, 2, id, "clearing affinity must clear history as well")
}

func TestRequestMatchingAWSBMatrix(t *testing.T) {
	tree, err := os.ReadFile("../web/src/features/channels/lib/awsb-first-turn.json")
	require.NoError(t, err)
	rule, err := requestmatch.Decode(tree)
	require.NoError(t, err)
	const enabled = `"thinking":{"type":"enabled","budget_tokens":2048}`
	const adaptive = `"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"high"}`
	for _, branch := range []struct {
		models   []string
		thinking string
	}{
		{[]string{"claude-haiku-4-5", "claude-haiku-4-5-20251001", "claude-opus-4-6", "claude-sonnet-4-6"}, enabled},
		{[]string{"claude-haiku-5-5", "claude-opus-4-7", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5", "claude-sonnet-5", "claude-sonnet-5-5", "claude-sonnet-5-6"}, adaptive},
	} {
		for _, name := range branch.models {
			for _, limit := range []int{4096, 8192} {
				for _, ua := range []string{"python-requests/2.32.5", "claude-history-check/1.0", "claude-code/1.0"} {
					t.Run(fmt.Sprintf("%s/%d/%s", name, limit, ua), func(t *testing.T) {
						body := fmt.Sprintf(`{"model":%q,"stream":%t,"max_tokens":%d,%s,"messages":[{"role":"user","content":"%s"}]}`, name, ua == "claude-code/1.0", limit, branch.thinking, strings.Repeat("中", 44)+"x")
						in := NewMatchingInput(name, "/v1/messages", "", []byte(body))
						in.Method, in.UserAgent = "POST", ua
						var steps []requestmatch.Step
						assert.Equal(t, "matched", rule.Decide(in, false, &steps))
					})
				}
			}
		}
	}
	const base = `{"stream":false,"max_tokens":8192,` + adaptive + `,"messages":[{"role":"user","content":"hi"}]}`
	for _, tc := range []struct{ label, from, to string }{
		{"missing display", `,"display":"summarized"`, ""},
		{"wrong effort", `"high"`, `"medium"`},
		{"missing effort", `,"output_config":{"effort":"high"}`, ""},
		{"null budget", `"adaptive"`, `"adaptive","budget_tokens":null`},
		{"explicit budget", `"adaptive"`, `"adaptive","budget_tokens":2048`},
		{"over limit", "8192", "8193"},
		{"empty tools", `"stream"`, `"tools":[],"stream"`},
		{"tool", `"stream"`, `"tools":[{"name":"test"}],"stream"`},
		{"choice", `"stream"`, `"tool_choice":{"type":"none"},"stream"`},
		{"metadata", `"stream"`, `"metadata":{"user_id":"u"},"stream"`},
		{"system null", `"stream"`, `"system":null,"stream"`},
		{"empty content", `"hi"`, `""`},
		{"stream null", `false`, `null`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			require.Equal(t, 1, strings.Count(base, tc.from))
			in := NewMatchingInput("claude-opus-4-7", "/v1/messages", "", []byte(strings.Replace(base, tc.from, tc.to, 1)))
			in.Method, in.UserAgent = "POST", "python-requests/2.32.5"
			var steps []requestmatch.Step
			assert.Equal(t, "excluded", rule.Decide(in, false, &steps))
		})
	}
}

func TestRequestMatchingAWSBPriorityAndRetryHistory(t *testing.T) {
	tree, err := os.ReadFile("../web/src/features/channels/lib/awsb-first-turn.json")
	require.NoError(t, err)
	setting := `{"request_matching":` + string(tree) + `}`
	const name = "claude-opus-4-7"
	const ua = "python-requests/2.32.5"
	for _, cache := range []bool{false, true} {
		for _, tc := range []struct {
			label                string
			priorityA, priorityB int64
			both                 bool
			agents               []string
			want                 []int
		}{
			{"same priority", 0, 0, false, []string{ua}, []int{4, 2}},
			{"higher ordinary", 0, 10, false, []string{ua}, []int{2, 4}},
			{"excluded despite high priority", 10, 0, false, []string{ua + " extra"}, []int{2}},
			{"duplicate UA", 0, 0, false, []string{ua, ua}, []int{2}},
			{"no match no fallback", 10, 0, true, []string{"unknown"}, nil},
			{"bound to successful retry", 10, 0, true, []string{ua}, []int{4, 2}},
		} {
			t.Run(fmt.Sprintf("cache=%t/%s", cache, tc.label), func(t *testing.T) {
				db := setupChannelSelectAutoGroupsTest(t)
				affinity := operation_setting.GetChannelAffinitySetting()
				saved := *affinity
				t.Cleanup(func() { *affinity = saved })
				*affinity = operation_setting.ChannelAffinitySetting{
					Enabled: true, DefaultTTLSeconds: 60, MaxEntries: 100,
					Rules: []operation_setting.ChannelAffinityRule{{
						Name: "awsb-retry", ModelRegex: []string{"^claude-.*$"}, PathRegex: []string{"/v1/messages"}, SessionMode: "prefer",
						KeySources: []operation_setting.ChannelAffinityKeySource{{Type: "gjson", Path: "metadata.user_id"}},
					}},
				}
				require.False(t, common.RedisEnabled, "this fixture needs the local affinity cache")
				if tc.both {
					t.Cleanup(func() { ClearChannelAffinityCacheAll() })
				}
				for _, id := range []int{2, 4} {
					ch := &model.Channel{Id: id, Name: fmt.Sprint(id), Type: constant.ChannelTypeAnthropic, Key: "fixture", Group: "default", Models: name, Status: common.ChannelStatusEnabled, Priority: &tc.priorityB}
					if id == 4 {
						ch.Priority = &tc.priorityA
					}
					if id == 4 || tc.both {
						ch.Setting = &setting
					}
					require.NoError(t, db.Create(ch).Error)
					require.NoError(t, db.Create(&model.Ability{Group: "default", Model: name, ChannelId: id, Enabled: true, Priority: ch.Priority}).Error)
				}
				model.InitChannelCache()
				common.MemoryCacheEnabled = cache
				first := fmt.Sprintf(`{"role":"user","content":"priority-%t"}`, cache)
				request := func(messages string, agents []string, token int) *RetryParam {
					body := `{"model":"` + name + `","stream":false,"max_tokens":8192,"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"high"},"messages":[` + messages + `]}`
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest("POST", "/v1/messages?beta=true", strings.NewReader(body))
					c.Request.Header.Set("Content-Type", "application/json")
					for _, agent := range agents {
						c.Request.Header.Add("User-Agent", agent)
					}
					common.SetContextKey(c, constant.ContextKeyUserId, 801)
					common.SetContextKey(c, constant.ContextKeyTokenId, token)
					return &RetryParam{Ctx: c, TokenGroup: "default", ModelName: name}
				}
				param := request(first, tc.agents, 51)
				ch, _, selErr := SelectChannelForRequest(param.Ctx, name, param)
				if len(tc.want) == 0 {
					require.Nil(t, ch)
					require.NotNil(t, selErr)
					return
				}
				require.Nil(t, selErr)
				for i, id := range tc.want {
					require.NotNil(t, ch)
					require.Equal(t, id, ch.Id)
					common.SetContextKey(param.Ctx, constant.ContextKeyChannelId, id)
					if tc.both && i == 0 {
						busy := types.NewErrorWithStatusCode(fmt.Errorf("upstream busy"), types.ErrorCodeBadResponseStatusCode, 503)
						require.Equal(t, "stop", DecideRelayRetry(param.Ctx, busy, 0).Action)
						require.Equal(t, "retry", DecideRelayRetry(param.Ctx, busy, 1).Action)
					}
					if tc.both && i == 1 {
						break
					}
					AppendUsedChannel(param.Ctx, id)
					param.IncreaseRetry()
					var retryErr error
					ch, _, retryErr = CacheGetRandomSatisfiedChannel(param)
					require.NoError(t, retryErr)
				}
				if !tc.both {
					assert.Nil(t, ch)
					return
				}
				// Neither channel allows a follow-up without an exact successful history.
				history := first + `,{"role":"assistant","content":"ok"},{"role":"user","content":"next"}`
				before := request(history, []string{"other"}, 51)
				candidate, _, _ := SelectChannelForRequest(before.Ctx, name, before)
				require.Nil(t, candidate)
				RecordClaudeConversation(param.Ctx, []byte(`{"content":[{"type":"text","text":"ok"}]}`))
				next := request(history, []string{"other"}, 51)
				candidate, _, selErr = SelectChannelForRequest(next.Ctx, name, next)
				require.Nil(t, selErr)
				require.NotNil(t, candidate)
				assert.Equal(t, 2, candidate.Id)
				other := request(history, []string{"other"}, 52)
				candidate, _, _ = SelectChannelForRequest(other.Ctx, name, other)
				assert.Nil(t, candidate)
				common.SetContextKey(next.Ctx, constant.ContextKeyChannelId, 2)
				for _, reply := range []string{
					`{"error":{"message":"failed"},"content":[{"type":"text","text":"bad"}]}`,
					`{"content":[{"type":"text","text":"bad"}]`,
					`{"content":[]}`,
				} {
					RecordClaudeConversation(next.Ctx, []byte(reply))
				}
				ctx, cancel := context.WithCancel(next.Ctx.Request.Context())
				next.Ctx.Request = next.Ctx.Request.WithContext(ctx)
				cancel()
				RecordClaudeConversation(next.Ctx, []byte(`{"content":[{"type":"text","text":"bad"}]}`))
				third := request(history+`,{"role":"assistant","content":"bad"},{"role":"user","content":"again"}`, []string{"other"}, 51)
				candidate, _, selErr = SelectChannelForRequest(third.Ctx, name, third)
				require.NotNil(t, selErr)
				assert.Nil(t, candidate)
				replay := request(history, []string{"other"}, 51)
				candidate, _, selErr = SelectChannelForRequest(replay.Ctx, name, replay)
				require.Nil(t, selErr)
				require.NotNil(t, candidate)
				assert.Equal(t, 2, candidate.Id, "cancellation must leave the prior successful history usable")
			})
		}
	}
}
