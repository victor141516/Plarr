package server

import (
	"encoding/json"
	"net/http"
)

func jsonResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// failure is an error as API clients see it. The player reads the status: it
// reopens on 409 and does not retry other 4xx or 500.
type failure struct {
	status        int
	code, message string
}

func (f failure) write(w http.ResponseWriter) { problem(w, f.status, f.code, f.message) }

func problem(w http.ResponseWriter, status int, code, message string) {
	jsonResponse(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}
