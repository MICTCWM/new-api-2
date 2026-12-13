package model

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
)

// RawPayloadOtherKey is the reserved "other" map key used to carry the upstream
// snapshot from the relay controller into RecordErrorLog. It is always removed
// before the user-visible JSON is serialized.
const RawPayloadOtherKey = "__raw_payload"

// LogPayload stores the untouched upstream error material. It lives in the
// primary database (not the log database) and is only readable by admins.
type LogPayload struct {
	RequestId      string `json:"request_id" gorm:"primaryKey;type:varchar(64)"`
	LogId          int    `json:"log_id" gorm:"index"`
	UpstreamStatus int    `json:"upstream_status"`
	UpstreamCode   string `json:"upstream_code" gorm:"type:varchar(128);default:''"`
	Body           string `json:"body" gorm:"type:mediumtext"`
	Headers        string `json:"headers" gorm:"type:mediumtext"`
	OtherSnapshot  string `json:"other_snapshot" gorm:"type:mediumtext"`
	CreatedAt      int64  `json:"created_at" gorm:"bigint;index"`
}

func SaveLogPayload(requestID string, logID int, raw *types.UpstreamRawSnapshot) error {
	if requestID == "" || raw == nil || DB == nil {
		return nil
	}
	payload := &LogPayload{
		RequestId:      requestID,
		LogId:          logID,
		UpstreamStatus: raw.StatusCode,
		UpstreamCode:   raw.ErrorCode,
		Body:           raw.Body,
		Headers:        raw.Headers,
		OtherSnapshot:  raw.OtherSnapshot,
		CreatedAt:      common.GetTimestamp(),
	}
	return DB.Save(payload).Error
}

func GetLogPayloadByLogID(logID int) (*LogPayload, error) {
	if DB == nil {
		return nil, nil
	}
	var payload LogPayload
	err := DB.Where("log_id = ?", logID).Order("created_at desc").First(&payload).Error
	if err != nil {
		return nil, err
	}
	return &payload, nil
}

// CleanupLogPayloads removes payloads older than the given timestamp.
func CleanupLogPayloads(before int64) (int64, error) {
	if DB == nil {
		return 0, nil
	}
	result := DB.Where("created_at < ?", before).Delete(&LogPayload{})
	return result.RowsAffected, result.Error
}
