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
	if got := cases[2].ClassName; got != "tab\tok" {
		t.Errorf("classname = %q, want %q (the tab kept)", got, "tab\tok")
	}
}

func TestReplaceDisallowedKeepsWhatXMLAllows(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"plain", "plain"},
		{"del \x7f and next line \xc2\x85", "del \x7f and next line \u0085"},
		{"already \uFFFD", "already \uFFFD"},
		{"nul \x00", "nul \uFFFD"},
		{"surrogate \xed\xa0\x80", "surrogate \uFFFD\uFFFD\uFFFD"},
		{"nonchar \xef\xbf\xbe \xef\xbf\xbf", "nonchar \uFFFD \uFFFD"},
		{"truncated \xe2\x82", "truncated \uFFFD\uFFFD"},
	} {
		if got := string(replaceDisallowed([]byte(c.in))); got != c.want {
			t.Errorf("replaceDisallowed(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	clean := []byte("<a/>")
	if got := replaceDisallowed(clean); &got[0] != &clean[0] {
		t.Error("a clean report was copied, want it returned as is")
	}
}

func TestReadKeepsABadCharacterInAFailureBodyAndRefusesOneInATagName(t *testing.T) {
	cases, ok := Read([]byte("<testsuite><testcase name=\"f\"><failure>boom\x00</failure></testcase></testsuite>"))
	if !ok || len(cases) != 1 || cases[0].Failure == nil || cases[0].Failure.Body != "boom\uFFFD" {
		t.Fatalf("got %+v, %v; want one failure with body %q", cases, ok, "boom\uFFFD")
	}
	if _, ok := Read([]byte("<testsuite><test\x00case name=\"x\"/></testsuite>")); ok {
		t.Error("a bad character in a tag name read as well-formed, want ok false")
	}
}
