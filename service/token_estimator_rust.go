//go:build rusttoken && cgo

package service

/*
#cgo LDFLAGS: ${SRCDIR}/../rust/token-estimator/target/release/libtoken_estimator.a
#cgo linux LDFLAGS: -ldl -lpthread -lm
#cgo noescape newapi_token_scan
#cgo nocallback newapi_token_scan
#include <stddef.h>
#include <stdint.h>
int32_t newapi_token_scan(const uint8_t *text, size_t len,
    const uint8_t *classes, size_t class_count,
    const double *weights, size_t weight_count, double *sum, uint8_t word);
*/
import "C"

import (
	"unicode"
	"unsafe"
)

// The Rust scanner borrows this Go Unicode table and the provider weights only
// for the duration of the call. Neither contains pointers or changes after init.
var runeTokenClasses [unicode.MaxRune + 1]uint8

func init() {
	for r := range runeTokenClasses {
		runeTokenClasses[r] = classifyRune(rune(r))
	}
}

func (s *tokenEstimate) scan(text string, weights *tokenWeights) {
	// Avoid cgo overhead for tiny chunks. Go also handles malformed UTF-8,
	// counting each invalid byte separately as in a range over a Go string.
	if len(text) < 32 || !s.scanRust(text, weights) {
		s.scanGo(text, weights)
	}
}

func (s *tokenEstimate) scanRust(text string, weights *tokenWeights) bool {
	if text == "" {
		return true // unsafe.StringData may be nil for an empty string.
	}
	word := C.newapi_token_scan(
		(*C.uint8_t)(unsafe.Pointer(unsafe.StringData(text))), C.size_t(len(text)),
		(*C.uint8_t)(&runeTokenClasses[0]), C.size_t(len(runeTokenClasses)),
		(*C.double)(&weights[0]), C.size_t(len(weights)), (*C.double)(&s.sum), C.uint8_t(s.word),
	)
	if word < 0 {
		return false
	}
	s.word = uint8(word)
	return true
}
