package junitxml

import "testing"

func TestReadFindsCasesAtAnyDepth(t *testing.T) {
	cases, ok := Read([]byte(`<testsuites><testsuite><testcase classname="a" name="p"/><testcase name="f"><failure message="m"/></testcase><testcase name="s"><skipped/></testcase></testsuite></testsuites>`))
	if !ok || len(cases) != 3 {
		t.Fatalf("got %v, %v", cases, ok)
	}
	if cases[0].ClassName != "a" || cases[1].Failure == nil || cases[1].Failure.Message != "m" || cases[2].Skipped == nil {
		t.Errorf("cases = %+v", cases)
	}
}

func TestReadRefusesEmptyAndMalformed(t *testing.T) {
	for _, in := range []string{"", "  \n", "<testsuite><testcase", "not xml"} {
		if _, ok := Read([]byte(in)); ok {
			t.Errorf("Read(%q) ok, want false", in)
		}
	}
}

// A Jest title ending in a NUL byte (recorded from jest-junit on a real pull
// request) and a byte that is not UTF-8 cost only themselves: every case is
// read, the bad characters as U+FFFD.
func TestReadReplacesCharactersXMLDoesNotAllow(t *testing.T) {
	report := "<testsuites><testsuite>" +
		"<testcase classname=\"duration rounding reports the original unsupported unit ms\x00\" name=\"unit ms\x00\"/>" +
		"<testcase classname=\"b\xff\" name=\"p\"><failure message=\"m\x01\"/></testcase>" +
		"<testcase classname=\"tab\tok\" name=\"t\"/>" +
		"</testsuite></testsuites>"
	cases, ok := Read([]byte(report))
	if !ok || len(cases) != 3 {
		t.Fatalf("got %d cases, ok %v; want 3, true", len(cases), ok)
	}
	if got, want := cases[0].Name, "unit ms�"; got != want {
		t.Errorf("name = %q, want %q", got, want)
	}
	if got, want := cases[1].ClassName, "b�"; got != want {
		t.Errorf("classname = %q, want %q", got, want)
	}
	if cases[1].Failure == nil || cases[1].Failure.Message != "m�" {
		t.Errorf("failure = %+v, want message %q", cases[1].Failure, "m�")
	}
	if got := cases[2].ClassName; got != "tab ok" && got != "tab\tok" {
		t.Errorf("classname = %q, want the tab kept", got)
	}
}
