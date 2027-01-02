package controller

import (
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
)

// RelayDoubaoAsset leaves ownership, IDs, status and pagination to the upstream library.
func RelayDoubaoAsset(c *gin.Context) {
	base := strings.TrimRight(common.GetContextKeyString(c, constant.ContextKeyChannelBaseUrl), "/")
	key := common.GetContextKeyString(c, constant.ContextKeyChannelKey)
	if base == "" || key == "" {
		c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{"error": "asset channel unavailable"})
		return
	}
	for _, param := range c.Params {
		if param.Value == "." || param.Value == ".." || strings.ContainsAny(param.Value, "/\\%") {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid asset path"})
			return
		}
	}
	settings, _ := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting)
	path := c.Request.URL.EscapedPath()
	if settings.DoubaoAssetProtocol == "gravity" {
		// Video tasks need the configured /doubao suffix. Only asset routes
		// supply their own complete path relative to the upstream root.
		base = strings.TrimSuffix(base, "/doubao")
	} else {
		path = strings.TrimPrefix(path, "/doubao")
		if !strings.HasPrefix(path, "/v3/") {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid asset path"})
			return
		}
	}
	var body io.Reader
	if c.Request.Body != nil && c.Request.Body != http.NoBody {
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			status := http.StatusBadRequest
			if common.IsRequestBodyTooLargeError(err) {
				status = http.StatusRequestEntityTooLarge
			}
			c.AbortWithStatusJSON(status, gin.H{"error": "invalid request body"})
			return
		}
		if storage.Size() > 0 {
			body = common.NewReplayableBodyReader(storage)
		}
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), c.Request.Method, base+path, body)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{"error": "invalid asset upstream"})
		return
	}
	channel.ApplyUpstreamBodyMetadata(req, body)
	req.URL.RawQuery = c.Request.URL.RawQuery
	req.Header.Set("Authorization", "Bearer "+key)
	for _, name := range []string{"Content-Type", "Accept", "Content-Encoding"} {
		if value := c.GetHeader(name); value != "" {
			req.Header.Set(name, value)
		}
	}
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelSetting: settings}}
	resp, err := channel.DoRequest(c, req, info)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{"error": "asset upstream request failed"})
		return
	}
	defer resp.Body.Close()
	for _, name := range []string{"Content-Type", "Content-Encoding", "Retry-After", "X-Request-Id"} {
		if value := resp.Header.Get(name); value != "" {
			c.Header(name, value)
		}
	}
	c.Status(resp.StatusCode)
	_, _ = io.Copy(c.Writer, resp.Body)
}
