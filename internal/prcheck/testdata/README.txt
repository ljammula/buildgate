Fixtures of the report readers (ParseReport, ReadLeg). Each is the report file
of a real run of a throwaway project (four tests or fewer: one passing, one
failing, one skipped), not hand-written.

pytest/report.xml        Recorded: pytest 8.4.2, `python3 -m pytest --junitxml=report.xml`.
                         Cases: test_ok passes, test_bad fails an assert, test_err raises
                         (pytest writes it as a <failure>), test_skipped is skipped.
                         The hostname attribute and the temp-directory prefix of the
                         skip location were removed.
go-test-json/report.json Recorded: go 1.26 `go test -json ./...`. TestOK passes, TestBad
                         fails, TestSkip is skipped, TestSub passes with the subtest
                         TestSub/inner.
vitest/report.xml        Recorded: vitest (latest from npm on 2026-12-05) with
                         `--reporter=junit --outputFile=report.xml`. Cases: "add > ok"
                         passes, "add > bad" fails, "add > skipped" is skipped. The
                         hostname attribute was removed.
surefire/report.xml      Copied, not recorded here: no Maven is installed on this machine.
                         It is the real Surefire 3.2.5 report recorded for
                         internal/reproduction (a test that times out, an <error>).
