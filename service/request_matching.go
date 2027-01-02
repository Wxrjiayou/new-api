package service

import (
	"errors"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	channelDto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/requestmatch"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

// NewMatchingInput uses only local text metadata. Media must never trigger a
// download during selection or a draft test. Keep billing context untouched.
func NewMatchingInput(name, path, protocol string, body []byte) *requestmatch.Input {
	if protocol == "" {
		switch {
		case strings.HasSuffix(path, "/messages"):
			protocol = "claude_messages"
		case strings.HasSuffix(path, "/chat/completions"):
			protocol = "openai_chat"
		case strings.HasSuffix(path, "/responses"):
			protocol = "openai_responses"
		case strings.Contains(path, ":generateContent") || strings.Contains(path, ":streamGenerateContent"):
			protocol = "gemini"
		}
	}
	input := &requestmatch.Input{Model: name, Path: path, Protocol: protocol, Body: body}
	input.Estimate = func() (int, bool) {
		var req interface{ GetTokenCountMeta() *types.TokenCountMeta }
		info := &relaycommon.RelayInfo{}
		switch protocol {
		case "claude_messages":
			req = &dto.ClaudeRequest{}
			info.RelayFormat = types.RelayFormatClaude
		case "openai_chat":
			req = &dto.GeneralOpenAIRequest{}
			info.RelayFormat = types.RelayFormatOpenAI
		case "openai_responses":
			req = &dto.OpenAIResponsesRequest{}
		case "gemini":
			req = &dto.GeminiChatRequest{}
		default:
			return 0, false
		}
		if common.Unmarshal(body, req) != nil {
			return 0, false
		}
		meta := req.GetTokenCountMeta()
		if meta == nil || len(meta.Files) > 0 {
			return 0, false
		}
		local := &gin.Context{}
		common.SetContextKey(local, constant.ContextKeyOriginalModel, name)
		count, err := CountRequestToken(local, meta, info)
		return count, err == nil
	}
	return input
}

type routeCandidate struct {
	channel *model.Channel
	matched bool
}
type routeDecision struct {
	Channel int                 `json:"channel"`
	Result  string              `json:"result"`
	Steps   []requestmatch.Step `json:"steps,omitempty"`
}
type routeScope struct {
	model string
	group string
}

type requestRoute struct {
	model            string
	tokenGroup       string
	input            *requestmatch.Input
	groups           map[string][]routeCandidate
	decisions        []routeDecision
	preferred        int
	history          *claudeHistory
	continuation     bool
	signed           bool
	affinityRecorded bool
	version2         bool
	historyChecked   bool
	pinned           bool
}

const requestRouteKey = "request_matching_route"

func currentRoute(c *gin.Context) *requestRoute {
	if c == nil {
		return nil
	}
	v, _ := c.Get(requestRouteKey)
	r, _ := v.(*requestRoute)
	return r
}

func HasRequestRoute(c *gin.Context) bool { return currentRoute(c) != nil }
func (r *requestRoute) add(c *gin.Context, group, name string, ch *model.Channel) {
	rule, err := requestmatch.Parse(ch.Setting)
	if err != nil {
		r.decisions = append(r.decisions, routeDecision{ch.Id, "invalid_config", nil})
		return
	}
	var method, path string
	if c.Request != nil {
		method, path = c.Request.Method, c.Request.URL.Path
	}
	matched := rule.InScope(name, method, path)
	if matched {
		r.version2 = r.version2 || rule.Version == 2
		if r.input == nil {
			var data []byte

			if c.Request != nil {

				if c.Request.Body != nil && !strings.HasPrefix(c.ContentType(), "multipart/") {
					if store, e := common.GetBodyStorage(c); e == nil {
						if raw, readErr := store.Bytes(); readErr == nil {
							data = raw
						}
					}
				}
			}
			r.input = NewMatchingInput(name, path, "", data)
			r.input.Method = method
			if c.Request != nil {
				var agents []string
				for key, values := range c.Request.Header {
					if strings.EqualFold(key, "User-Agent") {
						agents = append(agents, values...)
					}
				}
				if len(agents) == 1 {
					r.input.UserAgent = agents[0]
				}
			}
		}
		if !r.historyChecked && !r.pinned && (rule.Version == 2 || rule.Root.FirstTurnOnly()) {
			r.historyChecked = true
			r.prepareClaudeHistory(c)
		}
		d := routeDecision{Channel: ch.Id}
		d.Result = rule.Decide(r.input, ch.Id == r.preferred || (r.pinned && rule.Version == 2), &d.Steps)
		r.decisions = append(r.decisions, d)
		if d.Result == "excluded" {
			return
		}
		matched = d.Result == "matched"
	}
	r.groups[group] = append(r.groups[group], routeCandidate{ch, matched})
}

func prepareRoute(c *gin.Context, name, group string, preferred int) error {
	scope := routeScope{name, group}
	if active := currentRoute(c); active != nil {
		if active.pinned || active.model == name && (active.tokenGroup == group || active.tokenGroup == "auto" && active.groups[group] != nil) {
			return nil
		}
		return errors.New("request scope changed during routing")
	}
	if checked, _ := c.Get("request_matching_checked"); checked == scope {
		return nil
	}
	groups := []string{group}
	if group == "auto" {
		groups = GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
	}
	route := &requestRoute{model: name, tokenGroup: group, preferred: preferred, groups: map[string][]routeCandidate{}}
	classified := map[int]routeCandidate{}
	seen := map[string]bool{}
	for _, g := range groups {
		if seen[g] {
			continue
		}
		seen[g] = true
		route.groups[g] = []routeCandidate{}
		channels, err := model.RequestCandidates(g, name, GetChannelConstraints(c).Filters)
		if err != nil {
			return err
		}
		for _, ch := range channels {
			if item, seen := classified[ch.Id]; seen {
				if item.channel != nil {
					route.groups[g] = append(route.groups[g], item)
				}
				continue
			}
			before := len(route.groups[g])
			route.add(c, g, name, ch)
			classified[ch.Id] = routeCandidate{}
			if len(route.groups[g]) > before {
				classified[ch.Id] = route.groups[g][before]
			}
		}
	}
	c.Set("request_matching_checked", scope)
	if len(route.decisions) > 0 {
		route.input = nil
		c.Set(requestRouteKey, route)
	}
	return nil
}

func (r *requestRoute) batch(group string) []*model.Channel {
	var batch []*model.Channel
	var priority int64
	var matched bool
	for _, item := range r.groups[group] {
		ch := item.channel
		if r.continuation && ch.Id == r.preferred {
			return []*model.Channel{ch}
		}
		p := ch.GetPriority()
		if len(batch) == 0 || p > priority || p == priority && item.matched && !matched {
			batch = nil
			priority = p
			matched = item.matched
		}
		if p == priority && matched == item.matched {
			batch = append(batch, ch)
		}
	}
	return batch
}

func (r *requestRoute) pick(c *gin.Context, g string) (*model.Channel, error) {
	if r.pinned {
		return nil, nil
	}
	for {
		batch := r.batch(g)
		if len(batch) == 0 {
			return nil, nil
		}
		var chosen *model.Channel
		for _, ch := range batch {
			if ch.Id == r.preferred {
				chosen = ch
				break
			}
		}
		if chosen == nil {
			if r.continuation && r.preferred != 0 {
				// In auto mode the bound channel may belong to a later group.
				for _, items := range r.groups {
					for _, item := range items {
						if item.channel.Id == r.preferred {
							return nil, nil
						}
					}
				}
			}
			if r.preferred != 0 && (r.signed || RequestPolicy(c).SessionMode == "strict") {
				return nil, errors.New("strict_session_binding_unavailable")
			}
			var err error
			chosen, err = model.PickRequestChannel(batch)
			if err != nil {
				return nil, err
			}
		}
		for group, items := range r.groups {
			r.groups[group] = slices.DeleteFunc(items, func(item routeCandidate) bool { return item.channel.Id == chosen.Id })
		}
		fresh, err := model.CacheGetChannel(chosen.Id)
		if err != nil {
			return nil, err
		}
		if fresh == nil || fresh.Status != common.ChannelStatusEnabled || !sameMatchingSetting(fresh.Setting, chosen.Setting) {
			continue
		}
		if ok, _ := model.ChannelSatisfiesFilters(fresh, r.model, GetChannelConstraints(c).Filters); !ok {
			continue
		}
		if chosen.Id == r.preferred {
			MarkChannelAffinityUsed(c, g, chosen.Id)
			if r.history != nil && r.history.hit {
				RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: chosen.Id, Group: g, Decision: PolicyDecision{Action: "match", Reason: "affinity_continuation", Source: "claude_history"}})
			}
		}
		r.preferred = 0
		return fresh, nil
	}
}

func sameMatchingSetting(a, b *string) bool { return a == b || a != nil && b != nil && *a == *b }
func selectCandidate(param *RetryParam, group string, retry int, filters []channelDto.ChannelFilter) (*model.Channel, error) {
	if route := currentRoute(param.Ctx); route != nil {
		return route.pick(param.Ctx, group)
	}
	return model.GetRandomSatisfiedChannel(group, param.ModelName, retry, filters)
}
