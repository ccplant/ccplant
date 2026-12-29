package nativeisolation

import (
	"net"
	"net/http"
	"os"
	"sync"
)

// Lease owns the only communication channels crossing the namespace boundary.
type Lease struct {
	gate                     *os.File
	gateMu                   sync.Mutex
	Runtime                  http.RoundTripper
	Done                     chan struct{}
	socket, control, runtime net.Conn
	once                     sync.Once
	result                   error
}
