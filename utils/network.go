package utils

import (
	"net"
	"strconv"
	"time"
)

// Endpoint represents the structure for an endpoint
type Endpoint struct {
	Name     string
	Internal *HostPort
	External *HostPort
}

type HostPort struct {
	Address string
	Port    int32
}

// String returns "address:port", with an IPv6 address in brackets ("[::1]:80")
// so the result can be dialed.
func (hp *HostPort) String() string {
	return net.JoinHostPort(hp.Address, strconv.Itoa(int(hp.Port)))
}

type MockOptions struct {
	DesiredEndpoint string
}

func TcpCheck(hp *HostPort, mock *MockOptions) bool {
	timeout := 5 * time.Second

	// For mocking output
	if mock != nil {
		return mock.DesiredEndpoint == hp.String()
	}

	conn, err := net.DialTimeout("tcp", hp.String(), timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
