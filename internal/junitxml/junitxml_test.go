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
