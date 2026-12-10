package fastmcp

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Names of the environment variables that configure the Host and Origin
// checks of the HTTP handler.
const (
	envAllowedHosts   = "FASTMCP_HTTP_ALLOWED_HOSTS"
	envAllowedOrigins = "FASTMCP_HTTP_ALLOWED_ORIGINS"
	envProtection     = "FASTMCP_HTTP_HOST_ORIGIN_PROTECTION"
)

// handlerSettings reads the Host and Origin settings from the environment
// as handler options. An empty variable counts as unset. Options the caller
// passes after these replace them.
func (s *Server) handlerSettings() ([]HandlerOption, error) {
	var opts []HandlerOption
	if value := s.getenv(envAllowedHosts); value != "" {
		hosts, err := stringList(envAllowedHosts, value)
		if err != nil {
			return nil, err
		}
		opts = append(opts, AllowedHosts(hosts...))
	}
	if value := s.getenv(envAllowedOrigins); value != "" {
		origins, err := stringList(envAllowedOrigins, value)
		if err != nil {
			return nil, err
		}
		opts = append(opts, AllowedOrigins(origins...))
	}
	if value := s.getenv(envProtection); value != "" {
		mode, err := protectionMode(value)
		if err != nil {
			return nil, err
		}
		opts = append(opts, func(c *handlerConfig) { c.protection = mode })
	}
	return opts, nil
}

// stringList reads a JSON array of strings.
func stringList(variable, value string) ([]string, error) {
	var list []string
	if err := json.Unmarshal([]byte(value), &list); err != nil || list == nil {
		return nil, fmt.Errorf("fastmcp: %s is %q, but it must be a JSON array of strings", variable, value)
	}
	return list, nil
}

// protectionMode reads true, false, or auto, in any case.
func protectionMode(value string) (protection, error) {
	switch strings.ToLower(value) {
	case "true":
		return protectionOn, nil
	case "auto":
		return protectionAuto, nil
	case "false":
		return protectionOff, nil
	}
	return protectionDefault, fmt.Errorf("fastmcp: %s is %q, but it must be true, false, or auto", envProtection, value)
}
