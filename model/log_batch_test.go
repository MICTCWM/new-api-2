package model

import (
	"fmt"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupLogBatchTest(t *testing.T) *gorm.DB {
	t.Helper()
	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", name)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Log{}))
	old := LOG_DB
	LOG_DB = db
	t.Cleanup(func() { LOG_DB = old })
	return db
}

func TestFlushLogBatch(t *testing.T) {
	db := setupLogBatchTest(t)
	batch := []*Log{
		{UserId: 1, CreatedAt: 1, Type: LogTypeConsume, Content: "a"},
		{UserId: 1, CreatedAt: 2, Type: LogTypeConsume, Content: "b"},
		{UserId: 1, CreatedAt: 3, Type: LogTypeConsume, Content: "c"},
	}
	flushLogBatch(batch)
	var count int64
	require.NoError(t, db.Model(&Log{}).Count(&count).Error)
	require.EqualValues(t, 3, count)
}

func TestEnqueueConsumeLogFallsBackWhenDisabled(t *testing.T) {
	db := setupLogBatchTest(t)
	old := common.LogBatchEnabled
	common.LogBatchEnabled = false
	t.Cleanup(func() { common.LogBatchEnabled = old })

	log := &Log{UserId: 1, CreatedAt: 1, Type: LogTypeConsume, Content: "sync"}
	require.NoError(t, enqueueConsumeLog(log))
	var count int64
	require.NoError(t, db.Model(&Log{}).Count(&count).Error)
	require.EqualValues(t, 1, count)
}
