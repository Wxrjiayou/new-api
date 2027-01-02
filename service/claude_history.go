package service

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/cachex"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Keep these keys separate from arbitrary client-provided metadata values.
var claudeHistoryCache = sync.OnceValue(func() *cachex.HybridCache[int] {
	return newChannelAffinityCache("new-api:claude_history:v1")
})

type claudeHistory struct {
	digest [sha256.Size]byte
	ttl    time.Duration
	hit    bool
}

// Extend a digest rather than retaining request bodies or signatures on the route.
func (h *claudeHistory) appendMessage(role string, content gjson.Result) bool {
	if !content.IsArray() && content.Type != gjson.String {
		return false
	}
	if content.IsArray() && content.Get("#").Int() == 1 {
		block := content.Get("0")
		if block.Get("type").Str == "text" && block.Get("text").Type == gjson.String && len(block.Map()) == 2 {
			content = block.Get("text")
		}
	}
	data, err := common.Marshal([]any{role, content.Value()})
	if err != nil {
		return false
	}
	hash := sha256.New()
	hash.Write(h.digest[:])
	hash.Write(data)
	hash.Sum(h.digest[:0])
	return true
}

func (r *requestRoute) prepareClaudeHistory(c *gin.Context) {
	messages := r.input.ClaudeConversation()
	if !messages.Exists() {
		return
	}
	setting := operation_setting.GetChannelAffinitySetting()
	state := RequestPolicy(c)
	if setting == nil || !setting.Enabled || state.SessionMode == "off" {
		return
	}
	mode, ttl := state.historyMode, state.historyTTL
	if meta, ok := getChannelAffinityMeta(c); ok {
		mode, ttl = state.SessionMode, meta.TTLSeconds
	}
	if mode == "" || mode == "off" {
		return
	}
	if ttl <= 0 {
		ttl = setting.DefaultTTLSeconds
	}
	if ttl <= 0 {
		ttl = 3600
	}
	user := common.GetContextKeyInt(c, constant.ContextKeyUserId)
	if user <= 0 {
		return
	}
	scope, err := common.Marshal([]any{user, common.GetContextKeyInt(c, constant.ContextKeyTokenId), r.tokenGroup, r.model})
	if err != nil {
		return
	}
	h := &claudeHistory{digest: sha256.Sum256(scope), ttl: time.Duration(ttl) * time.Second}
	turns := messages.Array()
	for i, turn := range turns {
		role, content := turn.Get("role").Str, turn.Get("content")
		if role == "assistant" && (content.Get(`#(type=="thinking").signature`).Str != "" || content.Get(`#(type=="redacted_thinking")`).Exists()) {
			r.signed = true
		}
		if i == len(turns)-1 && i > 0 && turns[i-1].Get("role").Str == "assistant" {
			id, found, err := claudeHistoryCache().Get(hex.EncodeToString(h.digest[:]))
			if err != nil {
				common.SysError("Claude conversation channel lookup failed")
			}
			if found && id > 0 {
				r.preferred = id
				if state.SessionMode == "" {
					state.SessionMode = mode
					state.SessionModeSource = "claude_history"
				}
				h.hit = true
			}
		}
		if !h.appendMessage(role, content) {
			return
		}
	}
	r.history = h
	r.continuation = r.input.MessageStats().HasAssistantHistory && r.preferred > 0
}

// Only persist the client-visible history after the complete reply was written.
func RecordClaudeConversation(c *gin.Context, response []byte) {
	route := currentRoute(c)
	if route == nil || route.history == nil || c.Request != nil && c.Request.Context().Err() != nil || !gjson.ValidBytes(response) || gjson.GetBytes(response, "error").Exists() {
		return
	}
	id := common.GetContextKeyInt(c, constant.ContextKeyChannelId)
	if id <= 0 {
		return
	}
	h := *route.history
	content := gjson.GetBytes(response, "content")
	if !content.IsArray() || content.Get("#").Int() == 0 || !h.appendMessage("assistant", content) {
		return
	}
	if err := claudeHistoryCache().SetWithTTL(hex.EncodeToString(h.digest[:]), id, h.ttl); err != nil {
		common.SysError("Claude conversation channel cache write failed")
	}
	RecordChannelAffinity(c, id)
	route.affinityRecorded = true
}
