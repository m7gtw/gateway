package neterr

import "syscall"

// Winsock error codes (winerror.h) for the POSIX names the gateway classifies.
var winsock = map[syscall.Errno]syscall.Errno{
	syscall.ECONNREFUSED: 10061, // WSAECONNREFUSED
	syscall.ECONNRESET:   10054, // WSAECONNRESET
	syscall.ECONNABORTED: 10053, // WSAECONNABORTED
	syscall.ETIMEDOUT:    10060, // WSAETIMEDOUT
	syscall.ENETUNREACH:  10051, // WSAENETUNREACH
	syscall.EHOSTUNREACH: 10065, // WSAEHOSTUNREACH
}
