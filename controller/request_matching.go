package controller

import (
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/requestmatch"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func PreviewChannelRule(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	ch, err := model.GetChannelById(id, false)
	if err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	rule, err := requestmatch.Parse(ch.Setting)
	if err != nil || rule == nil || rule.Root == nil {
		common.ApiErrorT(c, "Invalid request matching rule")
		return
	}
	common.ApiSuccess(c, gin.H{"version": rule.Version, "enabled": rule.Enabled, "root": rule.Root})
}

func TestChannelRule(c *gin.Context) {
	var req struct {
		Rule     common.RawMessage `json:"rule"`
		Protocol string            `json:"protocol"`
		Path     string            `json:"path"`
		Body     string            `json:"body"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	if common.DecodeJsonBody(c.Request.Body, &req) != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	rule, err := requestmatch.Decode(req.Rule)
	if err != nil || rule.Root == nil {
		common.ApiErrorT(c, "Invalid request matching rule")
		return
	}
	var payload struct {
		Model string `json:"model"`
	}
	if common.UnmarshalJsonStr(req.Body, &payload) != nil || payload.Model == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	in := service.NewMatchingInput(payload.Model, req.Path, req.Protocol, []byte(req.Body))
	if !in.Prepare() {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	steps := []requestmatch.Step{}
	applies := rule.Applies(payload.Model)
	matched := rule.Root.Evaluate(in, "root", &steps)
	common.ApiSuccess(c, gin.H{"applicable": applies, "matched": matched, "steps": steps, "input_tokens": in.Tokens, "message_stats": in.MessageStats()})
}
