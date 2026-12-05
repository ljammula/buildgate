// Package junitxml reads the test cases of a JUnit XML report, as pytest's
// --junitxml and Maven Surefire write it. It imports only the standard library.
package junitxml

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"unicode/utf8"
)

// Case is one <testcase> of a JUnit XML report, as pytest's
// --junitxml and Maven Surefire write it.
type Case struct {
	ClassName string   `xml:"classname,attr"`
	Name      string   `xml:"name,attr"`
	Failure   *Problem `xml:"failure"`
	Error     *Problem `xml:"error"`
	Skipped   *Problem `xml:"skipped"`
}

// Problem is a <failure>, <error> or <skipped> element.
type Problem struct {
	Message string `xml:"message,attr"`
	Type    string `xml:"type,attr"`
	Body    string `xml:",chardata"`
}

// Read returns every <testcase> of the report at any depth (a
// <testsuites> root or a bare <testsuite>). ok is false when the report is
// empty or not well-formed XML. A character XML 1.0 does not allow (a control
// character other than tab, newline and carriage return, U+FFFE, U+FFFF) or a
// byte that is not UTF-8 is read as U+FFFD: reporters copy test titles into
// the report unescaped, and one such title must not cost every other case.
func Read(report []byte) (cases []Case, ok bool) {
	if len(bytes.TrimSpace(report)) == 0 {
		return nil, false
	}
	dec := xml.NewDecoder(bytes.NewReader(replaceDisallowed(report)))
	sawRoot := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return cases, sawRoot
		}
		if err != nil {
			return nil, false
		}
		start, isStart := tok.(xml.StartElement)
		if !isStart {
			continue
		}
		sawRoot = true
		if start.Name.Local != "testcase" {
			continue
		}
		var c Case
		if dec.DecodeElement(&c, &start) != nil {
			return nil, false
		}
		cases = append(cases, c)
	}
}

// replaceDisallowed returns report with every character XML 1.0 does not
// allow, and every byte that is not UTF-8, replaced by U+FFFD. It returns
// report itself when there is none.
func replaceDisallowed(report []byte) []byte {
	clean := true
	for i := 0; i < len(report); {
		r, n := utf8.DecodeRune(report[i:])
		if !allowed(r, n) {
			clean = false
			break
		}
		i += n
	}
	if clean {
		return report
	}
	out := make([]byte, 0, len(report))
	for i := 0; i < len(report); {
		r, n := utf8.DecodeRune(report[i:])
		if allowed(r, n) {
			out = append(out, report[i:i+n]...)
		} else {
			out = utf8.AppendRune(out, utf8.RuneError)
		}
		i += n
	}
	return out
}

func allowed(r rune, size int) bool {
	switch {
	case r == utf8.RuneError && size == 1:
		return false
	case r == '\t' || r == '\n' || r == '\r':
		return true
	case r < 0x20, r == 0xFFFE, r == 0xFFFF:
		return false
	}
	return true
}
