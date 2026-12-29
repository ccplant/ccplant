//go:build !linux

package nativeisolation

import (
	"errors"
	"net/http"
)

func NewEgressHandler(hosts []string) (http.Handler, error) {
	if len(hosts) == 0 {
		return nil, nil
	}
	return nil, errors.New("native egress requires Linux")
}
