package main

import "testing"

func TestIsSlashCommand(t *testing.T) {
	for line, want := range map[string]bool{
		"/help":              true,
		"/remember a/b is x": true,
		"/typo":              true,
		"/home/me/Documents/paper.pdf can you read that": false,
		"/etc/hosts":  false,
		"hello /help": false,
	} {
		if got := isSlashCommand(line); got != want {
			t.Errorf("%q = %v, want %v", line, got, want)
		}
	}
}
