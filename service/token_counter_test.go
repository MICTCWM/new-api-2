package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mediaCountProbe struct {
	types.FileSource
	onInspect func()
}

func (p *mediaCountProbe) IsURL() bool {
	p.onInspect()
	return false
}

func TestLongContextCacheSettlementSharesCounter(t *testing.T) {
	// 初始化带后台清理的缓存，再进入虚拟时钟。
	simCleanupCache(t)
	messages := []string{"user first", "user second"}
	want := stationCacheSeededTotal(t, 90401, messages)
	synctest.Test(t, func(t *testing.T) {
		pool := common.NewLongContextCounter(1, time.Second)
		release, err := pool.Acquire(t.Context())
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
		c.Set(common.KeyLongContextCounter, pool)
		info := relaycommon.GenRelayInfoOpenAI(c, simOpenAIMessage("user first"))
		info.UserId, info.OriginModelName = 90401, stationCacheTestModel
		cancel()
		station, simulated := make(chan int, 1), make(chan int, 1)
		go func() { station <- lookupAndUpdateStationCache(info, messages) }()
		go func() {
			simulated <- lookupAndUpdateSimulatedCache(info, messages[0], simulatedCacheCreationTTLClass5m).CreationTotal
		}()
		synctest.Wait()
		<-time.After(2 * time.Second)
		synctest.Wait()
		assert.Empty(t, station)
		assert.Empty(t, simulated)
		release()
		assert.Equal(t, want, <-station)
		assert.Equal(t, CountTextToken(messages[0], stationCacheTestModel), <-simulated)
		release, err = pool.Acquire(t.Context())
		require.NoError(t, err)
		release()
	})
}

func TestLongContextEmptyTextSkipsCounter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := common.NewLongContextCounter(1, time.Second)
		release, err := pool.Acquire(t.Context())
		require.NoError(t, err)
		defer release()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Set(common.KeyLongContextCounter, pool)
		meta := &types.TokenCountMeta{Files: []*types.FileMeta{types.NewFileMeta(types.FileTypeAudio, nil)}}
		info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAIResponses}
		got, err := EstimateChannelCapacityTokens(c, meta, info)
		require.NoError(t, err)
		assert.Equal(t, 256, got)
	})
}

func TestLongContextCounterReleasedBeforeMedia(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := common.NewLongContextCounter(1, time.Second)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Set(common.KeyLongContextCounter, pool)
		inspected := false
		source := &mediaCountProbe{onInspect: func() {
			release, err := pool.Acquire(c.Request.Context())
			require.NoError(t, err)
			release()
			inspected = true
		}}
		meta := &types.TokenCountMeta{TokenType: types.TokenTypeTextNumber, CombineText: "文本",
			Files: []*types.FileMeta{types.NewFileMeta(types.FileTypeAudio, source)}}
		info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAIResponses}
		release, err := pool.Acquire(t.Context())
		require.NoError(t, err)
		_, err = EstimateChannelCapacityTokens(c, meta, info)
		require.ErrorIs(t, err, common.ErrLongContextTimeout)
		assert.False(t, inspected)
		release()
		got, err := EstimateChannelCapacityTokens(c, meta, info)
		require.NoError(t, err)
		assert.True(t, inspected)
		assert.Equal(t, 2+256, got)
	})
}
