package admin

import (
	"net"
	"net/http"
	"strconv"
)

type inferenceListener struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

func directListener(address string) *inferenceListener {
	host, rawPort, err := net.SplitHostPort(address)
	port, portErr := strconv.Atoi(rawPort)
	if err != nil || portErr != nil || port < 1 || port > 65535 {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = ""
	}
	return &inferenceListener{Host: host, Port: port}
}

func (h *handler) inferenceListeners(w http.ResponseWriter, r *http.Request) {
	if _, err := h.authorizeOwnerRead(r); err != nil {
		h.writeAPIKeyAuthError(w, err)
		return
	}
	var addrs map[string]string
	if h.options.InferenceAddresses != nil {
		addrs = h.options.InferenceAddresses()
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]*inferenceListener{
		"openai": directListener(addrs["openai"]),
		"claude": directListener(addrs["anthropic"]),
	})
}
