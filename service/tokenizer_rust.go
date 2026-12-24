//go:build rusttoken && cgo

package service

/*
#cgo noescape newapi_bpe_init
#cgo nocallback newapi_bpe_init
#cgo noescape newapi_bpe_count
#cgo nocallback newapi_bpe_count
#include <stddef.h>
#include <stdint.h>
int32_t newapi_bpe_init(uint8_t encoding, const uint8_t *vocab, size_t len);
intptr_t newapi_bpe_count(uint8_t encoding, const uint8_t *text, size_t len,
    const uint16_t *classes, size_t class_count);
*/
import "C"

import (
	"math"
	"sync"
	"unicode"
	"unsafe"

	"github.com/tiktoken-go/tokenizer"
	"github.com/tiktoken-go/tokenizer/codec"
)

const (
	bpeCl100k         = 1
	bpeO200k          = 2
	minNativeBPEBytes = 4096
)

var (
	initCl100k = sync.OnceValue(func() bool { return initBPE(bpeCl100k, tokenizer.Cl100kBase, 100256) })
	initO200k  = sync.OnceValue(func() bool { return initBPE(bpeO200k, tokenizer.O200kBase, 199998) })
	bpeClasses = sync.OnceValue(newBPEClasses)
)

// Decode on a private codec: v0.6.2 lazily builds its reverse map without locking.
// Ranks are contiguous, and Decode preserves raw bytes, including partial UTF-8.
func initBPE(id C.uint8_t, name tokenizer.Encoding, size uint) bool {
	enc, err := tokenizer.Get(name)
	if err != nil || enc.GetName() != string(name) {
		return false
	}
	vocab := make([]byte, 0, size*9)
	for rank := range size {
		piece, err := enc.Decode([]uint{rank})
		if err != nil || len(piece) == 0 || len(piece) > 128 {
			return false
		}
		vocab = append(vocab, byte(len(piece)))
		vocab = append(vocab, piece...)
	}
	if _, err := enc.Decode([]uint{size}); err == nil {
		return false
	}
	return C.newapi_bpe_init(id, (*C.uint8_t)(&vocab[0]), C.size_t(len(vocab))) == 1
}

// regexp2 uses Go's Unicode categories, IsSpace and ToLower. The high byte
// holds the lowercase ASCII literal for case-insensitive contractions.
func newBPEClasses() []uint16 {
	const (
		upper = 1 << iota
		lower
		mark
		number
		space
	)
	classes := make([]uint16, unicode.MaxRune+1)
	for _, group := range []struct {
		ranges *unicode.RangeTable
		bits   uint16
	}{
		{unicode.Lu, upper}, {unicode.Lt, upper}, {unicode.Ll, lower},
		{unicode.Lm, upper | lower}, {unicode.Lo, upper | lower},
		{unicode.M, mark}, {unicode.N, number}, {unicode.White_Space, space},
	} {
		for _, span := range group.ranges.R16 {
			for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
				classes[r] = group.bits
			}
		}
		for _, span := range group.ranges.R32 {
			for r := span.Lo; r <= span.Hi; r += span.Stride {
				classes[r] = group.bits
			}
		}
	}
	for i := range classes {
		if r := unicode.ToLower(rune(i)); r <= unicode.MaxASCII {
			classes[i] |= uint16(r) << 8
		}
	}
	return classes
}

func countNativeBPE(enc tokenizer.Codec, text string) (int, bool) {
	if len(text) < minNativeBPEBytes || len(text) > math.MaxInt32 {
		return 0, false
	}
	c, ok := enc.(*codec.Codec)
	if !ok || c == nil {
		return 0, false
	}
	var id C.uint8_t
	switch tokenizer.Encoding(c.GetName()) {
	case tokenizer.O200kBase:
		if !initO200k() {
			return 0, false
		}
		id = bpeO200k
	case tokenizer.Cl100kBase:
		if !initCl100k() {
			return 0, false
		}
		id = bpeCl100k
	default:
		return 0, false
	}
	classes := bpeClasses()
	n := int(C.newapi_bpe_count(id,
		(*C.uint8_t)(unsafe.Pointer(unsafe.StringData(text))), C.size_t(len(text)),
		(*C.uint16_t)(&classes[0]), C.size_t(len(classes))))
	if n <= 0 || n > len(text) {
		return 0, false
	}
	return n, true
}
