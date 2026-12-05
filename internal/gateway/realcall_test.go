package gateway

import "github.com/m7gtw/gateway/internal/realcall"

// throughSession sends every provider call of s through the test's paid-call
// session: replayed from the recording, or live under the task's ceiling.
func throughSession(s *Server, rc *realcall.Session) {
	s.client = rc.Client()
	s.clientHTTP1 = s.client
}
