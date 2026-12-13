// Copyright (C) 2023-2026 QuantumNous
// SPDX-License-Identifier: AGPL-3.0-or-later

package operation_setting

import (
	"strings"

	"github.com/QuantumNous/new-api/setting/config"
)

// FingerprintSanitizeSetting controls the outbound normalization that keeps
// upstream vendor fingerprints (response headers, raw error bodies, upstream
// request ids) inside the gateway.
//
// The zero-value defaults are deliberately permissive for operators (all
// switches on) because the feature must be effective without touching the
// options table. Set enabled=false to fall back to the legacy behavior.
type FingerprintSanitizeSetting struct {
	Enabled         bool `json:"enabled"`
	HeaderWhitelist bool `json:"header_whitelist"`
	ErrorBody       bool `json:"error_body"`
	LogRedaction    bool `json:"log_redaction"`

	// Channels / Groups limit the rollout. Empty means "all".
	Channels []int    `json:"channels"`
	Groups   []string `json:"groups"`

	// RawBodyLimit caps the upstream body stored for admins, in bytes.
	RawBodyLimit int `json:"raw_body_limit"`
	// RawRetentionDays is used by the cleanup job, in days.
	RawRetentionDays int `json:"raw_retention_days"`
}

var fingerprintSanitizeSetting = FingerprintSanitizeSetting{
	Enabled:          true,
	HeaderWhitelist:  true,
	ErrorBody:        true,
	LogRedaction:     true,
	Channels:         []int{},
	Groups:           []string{},
	RawBodyLimit:     65536,
	RawRetentionDays: 30,
}

func init() {
	config.GlobalConfig.Register("fingerprint_sanitize", &fingerprintSanitizeSetting)
}

func GetFingerprintSanitizeSetting() *FingerprintSanitizeSetting {
	return &fingerprintSanitizeSetting
}

// FingerprintSanitizeAppliesToChannel reports whether the rollout scope covers
// the given channel. An empty channel list means every channel.
func FingerprintSanitizeAppliesToChannel(channelID int) bool {
	setting := &fingerprintSanitizeSetting
	if !setting.Enabled {
		return false
	}
	if len(setting.Channels) == 0 {
		return true
	}
	for _, candidate := range setting.Channels {
		if candidate == channelID {
			return true
		}
	}
	return false
}

// FingerprintSanitizeAppliesToGroup reports whether the rollout scope covers
// the given group. An empty group list means every group.
func FingerprintSanitizeAppliesToGroup(group string) bool {
	setting := &fingerprintSanitizeSetting
	if !setting.Enabled {
		return false
	}
	if len(setting.Groups) == 0 {
		return true
	}
	group = strings.TrimSpace(group)
	if group == "" {
		return false
	}
	for _, candidate := range setting.Groups {
		if strings.TrimSpace(candidate) == group {
			return true
		}
	}
	return false
}
