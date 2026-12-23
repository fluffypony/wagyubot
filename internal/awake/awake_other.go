//go:build !darwin && !linux && !windows

package awake

import "errors"

func hold() (func(), error) { return nil, errors.New("cannot keep this system awake") }
