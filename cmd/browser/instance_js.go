//go:build js

package main

// No single-instance hand-off in a web page (instance.go).

type instanceServer struct{}

func listenInstance(string, func([]string) bool) *instanceServer { return nil }
func (*instanceServer) close()                                   {}
func handOff(string, []string) bool                              { return false }
func handoffSupported() bool                                     { return false }
