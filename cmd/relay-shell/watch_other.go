//go:build !cgo || (!darwin && !linux)

package main

import "errors"

func currentLogins() ([]loginRecord, error) {
	return nil, errors.New("log: system login database unavailable in this build")
}
