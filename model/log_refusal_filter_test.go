package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// The refusal filter is a sentinel type that selects consumed logs whose
// upstream answer was refused with zero output. It must not disturb the
// regular consume filter used by the list, export, and statistics.
func TestRefusalLogFilterAndStat(t *testing.T) {
	oldLogDB := LOG_DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Log{}))
	LOG_DB = db
	t.Cleanup(func() { LOG_DB = oldLogDB })

	refusalOther := common.MapToJsonStr(map[string]any{
		"admin_info": map[string]any{
			"reject_reason": "claude_stop_reason=refusal",
		},
	})
	require.NoError(t, db.Create([]*Log{
		{Type: LogTypeConsume, CompletionTokens: 0, Quota: 100, Other: refusalOther},
		{Type: LogTypeConsume, CompletionTokens: 5, Quota: 200, Other: refusalOther},
		{Type: LogTypeConsume, CompletionTokens: 0, Quota: 300, Other: `{}`},
		{Type: LogTypeError, CompletionTokens: 0, Quota: 400, Other: refusalOther},
		{Type: LogTypeConsume, CompletionTokens: 0, Quota: 500, Other: common.MapToJsonStr(map[string]any{
			"admin_info": map[string]any{
				"reject_reason": "openai_finish_reason=content_filter",
			},
		})},
	}).Error)

	logs, total, err := GetAllLogs(LogFilter{Type: LogTypeFilterRefusal}, 0, 20)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, logs, 1)
	assert.Equal(t, 100, logs[0].Quota)

	_, consumeTotal, err := GetAllLogs(LogFilter{Type: LogTypeConsume}, 0, 20)
	require.NoError(t, err)
	assert.Equal(t, int64(4), consumeTotal)

	stat, err := SumUsedQuota(LogTypeFilterRefusal, 0, 0, "", "", "", 0, "")
	require.NoError(t, err)
	assert.Equal(t, 100, stat.Quota)
}
