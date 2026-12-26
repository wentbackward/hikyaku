package main

import (
	"errors"
	"strconv"

	"github.com/wentbackward/hikyaku/internal/config"
)

// loadOptions returns the options for loading the config file. strict is the
// CONFIG_STRICT environment variable; a value that is no boolean is an error,
// so that a typing error does not turn the check off.
func loadOptions(strict string) ([]config.ParseOption, error) {
	if strict == "" {
		return nil, nil
	}
	on, err := strconv.ParseBool(strict)
	switch {
	case err != nil:
		return nil, errors.New("CONFIG_STRICT must be true or false") //nolint:err113 // printed once, at the start
	case on:
		return []config.ParseOption{config.Strict()}, nil
	}
	return nil, nil
}
