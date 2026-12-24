//go:build !rusttoken || !cgo

package service

import "github.com/tiktoken-go/tokenizer"

func countNativeBPE(tokenizer.Codec, string) (int, bool) {
	return 0, false
}
