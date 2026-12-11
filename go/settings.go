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

// envMaskErrorDetails names the environment variable that turns on
// [WithMaskErrorDetails].
const envMaskErrorDetails = "FASTMCP_MASK_ERROR_DETAILS"

// maskErrorDetailsSetting reads FASTMCP_MASK_ERROR_DETAILS with lookup as
// Python's settings read a boolean: 1, true, t, yes, y, and on are true,
// and 0, false, f, no, n, and off are false, in any case. Any other value,
// the empty one included, is an error, as it stops a Python server from
// starting, because a masking setting that fails open sends internal error
// text to clients. An unset variable is false.
func maskErrorDetailsSetting(lookup func(string) (string, bool)) (bool, error) {
	value, set := lookup(envMaskErrorDetails)
	if !set {
		return false, nil
	}
	switch strings.ToLower(value) {
	case "0", "false", "f", "no", "n", "off":
		return false, nil
	case "1", "true", "t", "yes", "y", "on":
		return true, nil
	}
	return false, fmt.Errorf("fastmcp: %s is %q; want 1, true, t, yes, y, on, 0, false, f, no, n, or off, in any case", envMaskErrorDetails, value)
}
