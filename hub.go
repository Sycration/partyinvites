package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
)

type Hub struct {
	mu      sync.Mutex
	clients map[chan string]struct{}
}

func newHub() *Hub {
	return &Hub{clients: map[chan string]struct{}{}}
}

func (h *Hub) subscribe() chan string {
	ch := make(chan string, 8)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *Hub) unsubscribe(ch chan string) {
	h.mu.Lock()
	delete(h.clients, ch)
	h.mu.Unlock()
}

func (h *Hub) broadcast(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients {
		select {
		case ch <- name:
		default:
		}
	}
}

func (s *Server) apiCheckInStream(w http.ResponseWriter, r *http.Request) {
	if !s.sessions.check(r) {
		jsonErr(w, 401, "unauthorized")
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		jsonErr(w, 500, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	ch := s.hub.subscribe()
	defer s.hub.unsubscribe(ch)
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case name := <-ch:
			// a line break in a name would end the event early
			fmt.Fprintf(w, "data: %s\n\n", strings.Join(strings.Fields(name), " "))
			fl.Flush()
		}
	}
}
