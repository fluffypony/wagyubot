//go:build !darwin && !linux && !windows

package awake

import (
	"context"
	"errors"
)

func watch(func(context.Context), func(), func(bool)) (func(), error) {
	return nil, errors.New("this system does not tell when it sleeps")
}

func full() bool { return true }
