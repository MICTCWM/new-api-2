//go:build rusttoken && cgo

package middleware

/*
#cgo LDFLAGS: ${SRCDIR}/../rust/token-estimator/target/release/libtoken_estimator.a
#cgo linux LDFLAGS: -ldl -lpthread -lm
#cgo noescape newapi_request_route
#cgo nocallback newapi_request_route
#include <stddef.h>
#include <stdint.h>
int32_t newapi_request_route(const uint8_t *data, size_t len, size_t *spans);
*/
import "C"

func tryNativeRequestRoute(body []byte) (model, group string, stream, ok bool) {
	if len(body) < 4096 {
		return "", "", false, false
	}
	var spans [4]C.size_t
	n := C.size_t(len(body))
	flag := C.newapi_request_route((*C.uint8_t)(&body[0]), n, &spans[0])
	if flag < 0 || flag > 1 || spans[0] > spans[1] || spans[1] > n || spans[2] > spans[3] || spans[3] > n {
		return "", "", false, false
	}
	// Rust only borrows body during the call. Copy just the two fields out.
	return string(body[spans[0]:spans[1]]), string(body[spans[2]:spans[3]]), flag == 1, true
}
