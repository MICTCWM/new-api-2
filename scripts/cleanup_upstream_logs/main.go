// Command cleanup_upstream_logs rewrites historical error logs that still carry
// upstream vendor text and moves the removed metadata into log_payloads.
//
// Usage:
//
//	go run ./scripts/cleanup_upstream_logs --dry-run
//	go run ./scripts/cleanup_upstream_logs --batch=500 --limit=10000
//
// It must run with the same SQL_DSN / LOG_SQL_DSN environment as the gateway.
// ClickHouse log databases are refused because historical rows are immutable
// outside asynchronous ALTER UPDATE.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
)

var (
	statusPrefixPattern = regexp.MustCompile(`^status_code=(\d+)`)
	upstreamTextPattern = regexp.MustCompile(`(?i)(message_zh|bad response status code|[0-9a-f]{32,})`)
	movedFields         = []string{"error_code", "error_type", "channel_id", "channel_name", "channel_type", "admin_info"}
)

func main() {
	dryRun := flag.Bool("dry-run", true, "print the affected rows without writing (default)")
	apply := flag.Bool("apply", false, "write changes; required to disable dry-run")
	batchSize := flag.Int("batch", 500, "rows per batch")
	limit := flag.Int("limit", 0, "maximum rows to inspect (0 = all)")
	since := flag.Int64("since", 0, "only inspect logs with created_at >= this unix timestamp")
	flag.Parse()
	if *apply {
		*dryRun = false
	}

	if err := model.InitDB(); err != nil {
		fmt.Fprintf(os.Stderr, "init database: %v\n", err)
		os.Exit(1)
	}
	if os.Getenv("LOG_SQL_DSN") == "" {
		model.LOG_DB = model.DB
	} else if err := model.InitLogDB(); err != nil {
		fmt.Fprintf(os.Stderr, "init log database: %v\n", err)
		os.Exit(1)
	}
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		fmt.Fprintln(os.Stderr, "ClickHouse log database is not supported by this script; use ALTER TABLE UPDATE manually")
		os.Exit(2)
	}

	processed := 0
	affected := 0
	lastID := 0
	for {
		var logs []*model.Log
		query := model.LOG_DB.Where("type = ? AND id > ?", model.LogTypeError, lastID).Order("id asc").Limit(*batchSize)
		if *since > 0 {
			query = query.Where("created_at >= ?", *since)
		}
		if err := query.Find(&logs).Error; err != nil {
			fmt.Fprintf(os.Stderr, "query logs: %v\n", err)
			os.Exit(1)
		}
		if len(logs) == 0 {
			break
		}
		stop := false
		for _, log := range logs {
			if *limit > 0 && processed >= *limit {
				stop = true
				break
			}
			lastID = log.Id
			processed++
			newContent, rawSnapshot, newOther, needsChange := planLog(log)
			if !needsChange {
				continue
			}
			affected++
			if *dryRun {
				if affected <= 10 {
					fmt.Printf("[dry-run] log_id=%d content=%q\n", log.Id, common.LocalLogPreview(log.Content))
				}
				continue
			}
			if err := applyChange(log, newContent, rawSnapshot, newOther); err != nil {
				fmt.Fprintf(os.Stderr, "apply log %d: %v\n", log.Id, err)
				os.Exit(1)
			}
			if affected%500 == 0 {
				fmt.Printf("progress: scanned=%d affected=%d last_id=%d\n", processed, affected, lastID)
			}
		}
		if stop {
			break
		}
	}
	fmt.Printf("done: scanned=%d affected=%d dry_run=%t\n", processed, affected, *dryRun)
}

func planLog(log *model.Log) (string, *types.UpstreamRawSnapshot, string, bool) {
	if log == nil {
		return "", nil, "", false
	}
	contentNeedsChange := upstreamTextPattern.MatchString(log.Content)
	otherMap, _ := common.StrToMap(log.Other)
	removed := make(map[string]interface{})
	otherNeedsChange := false
	if otherMap != nil {
		for _, field := range movedFields {
			if value, ok := otherMap[field]; ok {
				removed[field] = value
				delete(otherMap, field)
				otherNeedsChange = true
			}
		}
	}
	if !contentNeedsChange && !otherNeedsChange {
		return log.Content, nil, log.Other, false
	}
	statusCode := 0
	if matches := statusPrefixPattern.FindStringSubmatch(log.Content); len(matches) == 2 {
		fmt.Sscanf(matches[1], "%d", &statusCode)
	}
	newContent := log.Content
	if contentNeedsChange {
		newContent = fmt.Sprintf("status_code=%d, upstream_error", statusCode)
	}
	removed["original_content"] = log.Content
	encoded, _ := json.Marshal(removed)
	snapshot := &types.UpstreamRawSnapshot{
		StatusCode:    statusCode,
		OtherSnapshot: string(encoded),
	}
	newOther := log.Other
	if otherNeedsChange {
		newOther = common.MapToJsonStr(otherMap)
	}
	return newContent, snapshot, newOther, true
}

func applyChange(log *model.Log, newContent string, snapshot *types.UpstreamRawSnapshot, newOther string) error {
	if strings.TrimSpace(log.RequestId) != "" {
		if existing, _ := model.GetLogPayloadByLogID(log.Id); existing == nil {
			if err := model.SaveLogPayload(log.RequestId, log.Id, snapshot); err != nil {
				return err
			}
		}
	}
	return model.LOG_DB.Model(&model.Log{}).Where("id = ?", log.Id).Updates(map[string]interface{}{
		"content": newContent,
		"other":   newOther,
	}).Error
}
