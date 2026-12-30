package main

import (
	"io"
	"testing"
)

func TestDefaultQuoteBoundary(t *testing.T) {
	for _, src := range []string{
		`print "${x:-can't}"`,
		`print "${x:-'$(print 'foo')'}"; print 'next'`,
		`print "${x:-a'b}"; print "${y:-c'd}"`,
	} {
		_, full, err := parseCommand(src, func() (string, error) {
			t.Errorf("unexpected continuation for %q", src)
			return "", io.EOF
		})
		if err != nil || full != src {
			t.Errorf("parse %q: %q, %v", src, full, err)
		}
	}
}

func TestDefaultQuoteRejectMalformed(t *testing.T) {
	for _, src := range []string{
		`print "${x:-ok}"; print 'bad; touch bad`,
		`print "${x:-'$(print 'foo)'}"; touch bad`,
		`print ${x:-'$(touch bad)}`,
		`print "${x:-$(print 'a)}"; touch bad`,
		`print "${x:-'$(print -r -- 'a$b')'}"; print 'bad; touch bad`,
	} {
		if _, _, err := parseCommand(src, func() (string, error) { return "", io.EOF }); err == nil {
			t.Errorf("accepted malformed command %q", src)
		}
	}
}
