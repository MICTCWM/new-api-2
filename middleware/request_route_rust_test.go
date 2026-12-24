//go:build rusttoken && cgo

package middleware

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeRequestRouteOwnsFields(t *testing.T) {
	body := []byte(`{"messages":[{"content":"` + strings.Repeat(`中文\n`, 2000) + `","model":"inner"}],"group":"组","model":"模型","stream":true}`)
	model, group, stream, ok := tryNativeRequestRoute(body)
	require.True(t, ok)
	clear(body)
	assert.Equal(t, "模型", model)
	assert.Equal(t, "组", group)
	assert.True(t, stream)
}
