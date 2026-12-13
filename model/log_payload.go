package model

import (
	"errors"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"

	"gorm.io/gorm"
)

// RawPayloadOtherKey is the reserved "other" map key used to carry the upstream
// snapshot from the relay controller into RecordErrorLog. It is always removed
// before the user-visible JSON is serialized.
const RawPayloadOtherKey = "__raw_payload"

// LogPayload stores the untouched upstream error material. It lives in the
// primary database (not the log database) and is only readable by admins.
type LogPayload struct {
	RequestId      string `json:"request_id" gorm:"primaryKey;type:varchar(64);not null"`
	LogId          int64  `json:"log_id" gorm:"index;not null;default:0"`
	UpstreamStatus int64  `json:"upstream_status" gorm:"not null;default:0"`
	UpstreamCode   string `json:"upstream_code" gorm:"type:varchar(128);not null;default:''"`
	Body           string `json:"body" gorm:"type:mediumtext"`
	Headers        string `json:"headers" gorm:"type:mediumtext"`
	OtherSnapshot  string `json:"other_snapshot" gorm:"type:mediumtext"`
	CreatedAt      int64  `json:"created_at" gorm:"bigint;not null;default:0;index"`
}

func SaveLogPayload(requestID string, logID int, raw *types.UpstreamRawSnapshot) error {
	if requestID == "" || raw == nil || DB == nil {
		return nil
	}
	var existing LogPayload
	err := DB.Where("request_id = ?", requestID).First(&existing).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		payload := &LogPayload{
			RequestId:      requestID,
			LogId:          int64(logID),
			UpstreamStatus: int64(raw.StatusCode),
			UpstreamCode:   raw.ErrorCode,
			Body:           raw.Body,
			Headers:        raw.Headers,
			OtherSnapshot:  raw.OtherSnapshot,
			CreatedAt:      common.GetTimestamp(),
		}
		return DB.Create(payload).Error
	}

	// Multiple attempts share one request id. Keep the first non-empty upstream
	// body and let later attempts refresh metadata/log id.
	updates := map[string]interface{}{"log_id": int64(logID)}
	if raw.OtherSnapshot != "" {
		updates["other_snapshot"] = raw.OtherSnapshot
	}
	if existing.Body == "" && raw.Body != "" {
		updates["body"] = raw.Body
		updates["headers"] = raw.Headers
		updates["upstream_status"] = int64(raw.StatusCode)
		updates["upstream_code"] = raw.ErrorCode
	}
	return DB.Model(&LogPayload{}).Where("request_id = ?", requestID).Updates(updates).Error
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

// GetLogPayloadsByLogIDs returns payloads keyed by log id for admin list
// enrichment. Missing ids are simply absent from the map.
func GetLogPayloadsByLogIDs(logIDs []int) map[int]*LogPayload {
	result := make(map[int]*LogPayload)
	if DB == nil || len(logIDs) == 0 {
		return result
	}
	var payloads []*LogPayload
	if err := DB.Where("log_id IN ?", logIDs).Find(&payloads).Error; err != nil {
		return result
	}
	for _, payload := range payloads {
		if payload == nil {
			continue
		}
		result[int(payload.LogId)] = payload
	}
	return result
}

// CleanupLogPayloads removes payloads older than the given timestamp.
func CleanupLogPayloads(before int64) (int64, error) {
	if DB == nil {
		return 0, nil
	}
	result := DB.Where("created_at < ?", before).Delete(&LogPayload{})
	return result.RowsAffected, result.Error
}
