
Write the command that tests this repository, for buildgate's .factory.yml, to exactly {proposal_path}, as one JSON object and nothing else:

{{"verify_command": "<one command>", "setup": ["<command>", "..."]}}

- `verify_command` is the one shell command that, run from the repository root of a fresh checkout after the setup commands, runs the repository's test suite and exits 0 when the tests pass. Take it from the repository's own documentation, CI workflows or build files, and run it here to confirm it passes. Prefer the command that runs the test runner directly (`pytest`, `go test ./...`, `npm test`, `mvn -q test`) over a wrapper that builds its own environments (`tox`, `nox`, `make ci`): the wrapper downloads at verify time.
- `setup` is optional: at most 8 commands a fresh checkout needs first, such as installing the package with its test dependencies. Leave it out when none is needed.
- Every program `verify_command` or a later setup command runs must exist in this image (`command -v <name>`) or be installed by an earlier `setup` command. List no program you did not check.
- Each command is one line. Run each command here. A command that fails only because a download is refused may still be proposed; say nothing else is unverified.
