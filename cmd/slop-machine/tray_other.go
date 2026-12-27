//go:build !windows

package main

func showTrayIcon(func() error, func()) (remove func()) { return func() {} }
