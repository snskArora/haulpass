//go:build !unix

package main

import "errors"

var errNoJobs = errors.New("background jobs are not supported on this platform")

func detach([]string, string) (chan struct{}, error) { return nil, errNoJobs }

func terminate(int) error { return errNoJobs }
