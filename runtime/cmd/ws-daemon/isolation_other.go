//go:build !linux

package main

import "errors"

func isolatedExec(string, []string) error { return errors.New("cloud isolation requires Linux") }
