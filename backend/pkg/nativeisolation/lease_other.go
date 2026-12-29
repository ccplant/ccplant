//go:build !linux

package nativeisolation

import (
	"errors"
	"net/http"
)

var unsupported = errors.New("shared native isolation is only supported on Linux")

func Check(string) error                                           { return unsupported }
func Init() error                                                  { return unsupported }
func Prepare(string, string, string, http.Handler) (*Lease, error) { return nil, unsupported }
func (*Lease) Commit() error                                       { return unsupported }
func (*Lease) WaitStarted() error                                  { return unsupported }
func (*Lease) Start() error                                        { return unsupported }
func (*Lease) Stop() error                                         { return unsupported }
func (*Lease) Abort()                                              {}
func (*Lease) Revoke()                                             {}
