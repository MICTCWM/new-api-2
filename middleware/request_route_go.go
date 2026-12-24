//go:build !rusttoken || !cgo

package middleware

func tryNativeRequestRoute(body []byte) (model, group string, stream, ok bool) {
	return "", "", false, false
}
