package common

import (
	"bytes"
	"compress/gzip"
	"io"
	"math"
	"net/http"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBodyStorageFromReaderLengthIsOnlyAHint(t *testing.T) {
	old := GetDiskCacheConfig()
	SetDiskCacheConfig(DiskCacheConfig{})
	t.Cleanup(func() { SetDiskCacheConfig(old) })

	payload := bytes.Repeat([]byte("chat "), 4096)
	size := int64(len(payload))
	for _, tc := range []struct {
		name        string
		hint, limit int64
		wantErr     error
	}{
		{"exact", size, size, nil},
		{"short hint", size / 2, size, nil},
		{"long hint", 1 << 20, 1 << 20, nil},
		{"unknown", -1, size, nil},
		{"extreme", math.MaxInt64, math.MaxInt64, nil},
		{"declared above limit", math.MaxInt64, size, nil},
		{"extra byte", size - 1, size - 1, ErrRequestBodyTooLarge},
		{"zero limit", size, 0, ErrRequestBodyTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storage, err := CreateBodyStorageFromReader(iotest.HalfReader(bytes.NewReader(payload)), tc.hint, tc.limit)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.Nil(t, storage)
				return
			}
			require.NoError(t, err)
			defer storage.Close()
			assert.False(t, storage.IsDisk())
			assert.Equal(t, size, storage.Size())
			got, err := storage.Bytes()
			require.NoError(t, err)
			assert.Equal(t, payload, got)
			if tc.hint > size {
				assert.LessOrEqual(t, int64(cap(got)), size*2, "avoid retaining an inflated hint")
			}
		})
	}

	// A reader error after exactly the advertised bytes must still surface.
	broken := io.MultiReader(bytes.NewReader(payload), iotest.ErrReader(io.ErrUnexpectedEOF))
	storage, err := CreateBodyStorageFromReader(broken, size, size)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Nil(t, storage)
}

func TestBodyStorageFromReaderCompressedLength(t *testing.T) {
	payload := bytes.Repeat([]byte("chat message "), 4096)
	var compressed bytes.Buffer
	w, err := gzip.NewWriterLevel(&compressed, gzip.HuffmanOnly)
	require.NoError(t, err)
	_, err = w.Write(payload)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	require.Less(t, compressed.Len(), len(payload))
	for _, limit := range []int{len(payload), len(payload) - 1} {
		r, err := gzip.NewReader(bytes.NewReader(compressed.Bytes()))
		require.NoError(t, err)
		storage, err := CreateBodyStorageFromReader(r, int64(compressed.Len()), int64(limit))
		require.NoError(t, r.Close())
		if limit < len(payload) {
			require.ErrorIs(t, err, ErrRequestBodyTooLarge)
			continue
		}
		require.NoError(t, err)
		defer storage.Close()
		got, err := storage.Bytes()
		require.NoError(t, err)
		assert.Equal(t, payload, got)
	}
}

func TestBodyStorageFromReaderDiskLimitAndReplay(t *testing.T) {
	old := GetDiskCacheConfig()
	SetDiskCacheConfig(DiskCacheConfig{Enabled: true, Path: t.TempDir(), ThresholdMB: 1, MaxSizeMB: 4})
	t.Cleanup(func() { SetDiskCacheConfig(old) })
	payload := bytes.Repeat([]byte("a"), 1<<20)
	size := int64(len(payload))
	for _, hint := range []int64{size, size / 2} {
		storage, err := CreateBodyStorageFromReader(bytes.NewReader(payload), hint, size)
		require.NoError(t, err)
		assert.True(t, storage.IsDisk())
		replay, err := storage.NewReader()
		require.NoError(t, err)
		got, err := io.ReadAll(replay)
		require.NoError(t, err)
		assert.Equal(t, payload, got)
		require.NoError(t, replay.Close())
		require.NoError(t, storage.Close())
		_, err = CreateBodyStorageFromReader(bytes.NewReader(payload), hint, size-1)
		require.ErrorIs(t, err, ErrRequestBodyTooLarge)
	}
}

func BenchmarkBodyStorageFromReader720K(b *testing.B) {
	old := GetDiskCacheConfig()
	SetDiskCacheConfig(DiskCacheConfig{})
	b.Cleanup(func() { SetDiskCacheConfig(old) })
	payload := bytes.Repeat([]byte(" hello"), 120000)
	for _, tc := range []struct {
		name string
		hint int64
	}{{"known", int64(len(payload))}, {"unknown", -1}} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(payload)))
			b.ReportAllocs()
			var got []byte
			var err error
			for b.Loop() {
				storage, readErr := CreateBodyStorageFromReader(bytes.NewReader(payload), tc.hint, 128<<20)
				if readErr != nil {
					require.NoError(b, readErr)
				}
				got, err = storage.Bytes()
				storage.Close()
			}
			require.NoError(b, err)
			require.Equal(b, payload, got)
		})
	}
}

func TestNewReplayableBodyReaderKeepsStorageLifecycleWithCaller(t *testing.T) {
	payload := []byte(`{"model":"test-model","input":"hello"}`)
	storage, err := CreateBodyStorage(payload)
	require.NoError(t, err)
	defer storage.Close()

	body := NewReplayableBodyReader(storage)
	assert.EqualValues(t, len(payload), body.Size())
	_, exposesCloser := any(body).(io.Closer)
	assert.False(t, exposesCloser, "the request body must not expose the storage closer")

	req, err := http.NewRequest(http.MethodPost, "https://example.com", body)
	require.NoError(t, err)
	require.NoError(t, req.Body.Close())

	replayBody, err := body.NewReader()
	require.NoError(t, err, "closing the HTTP request body must not close the storage")
	replay, err := io.ReadAll(replayBody)
	require.NoError(t, err)
	require.NoError(t, replayBody.Close())
	assert.Equal(t, payload, replay)

	require.NoError(t, storage.Close())
	_, err = body.NewReader()
	require.ErrorIs(t, err, ErrStorageClosed)
}
