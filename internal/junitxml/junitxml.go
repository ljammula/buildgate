// Package junitxml reads the test cases of a JUnit XML report, as pytest's
// --junitxml and Maven Surefire write it. It imports only the standard library.
package junitxml

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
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
// empty or not well-formed XML.
func Read(report []byte) (cases []Case, ok bool) {
	if len(bytes.TrimSpace(report)) == 0 {
		return nil, false
	}
	dec := xml.NewDecoder(bytes.NewReader(report))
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
