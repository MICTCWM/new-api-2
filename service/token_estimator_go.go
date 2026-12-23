//go:build !rusttoken || !cgo

package service

func (s *tokenEstimate) scan(text string, weights *tokenWeights) {
	s.scanGo(text, weights)
}
