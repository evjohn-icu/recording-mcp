package main

import (
	"errors"
	"net"
	"net/url"
	"os"
	"strings"

	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/generate"
)

// Model destinations are trusted startup configuration, never HTTP request data.
// Plain HTTP is restricted to literal loopback addresses or localhost.
func configuredBriefPolisher(endpoint, model, keyEnv string) (contextbrief.Polisher, error) {
	endpoint = strings.TrimSpace(endpoint)
	model = strings.TrimSpace(model)
	keyEnv = strings.TrimSpace(keyEnv)
	if endpoint == "" {
		if model != "" || keyEnv != "" {
			return nil, errors.New("brief polish: endpoint is required when model settings are supplied")
		}
		return nil, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("brief polish: invalid endpoint configuration")
	}
	if u.Scheme == "http" {
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, errors.New("brief polish: remote endpoint requires HTTPS")
		}
	}
	if model == "" {
		return nil, errors.New("brief polish: model is required")
	}
	key := ""
	if keyEnv != "" {
		key = os.Getenv(keyEnv)
		if strings.TrimSpace(key) == "" {
			return nil, errors.New("brief polish: configured key environment variable is empty")
		}
	}
	return &contextbrief.HTTPPolisher{Endpoint: endpoint, Model: model, APIKey: key}, nil
}

// configuredPiBriefPolisher reads only startup-selected provider configuration.
// No Pi sessions, auth stores, commands or user source databases are accessed.
// The safety rules live in generate.LoadPiChatConfig so the consolidation
// generator shares them; error text is restated with the brief-polish prefix.
func configuredPiBriefPolisher(path, provider, model string) (contextbrief.Polisher, error) {
	cfg, err := generate.LoadPiChatConfig(path, provider, model)
	if err != nil {
		return nil, errors.New(strings.Replace(err.Error(), "generate: pi ", "brief polish: ", 1))
	}
	return &contextbrief.HTTPPolisher{Endpoint: cfg.Endpoint, Model: cfg.Model, APIKey: cfg.APIKey}, nil
}
