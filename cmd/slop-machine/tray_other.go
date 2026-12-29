//go:build !windows && !darwin

package main

func showTrayIcon(func() error, func()) (remove func()) { return func() {} }
