
Also write the command that tests this repository, for buildgate's .factory.yml, to exactly {proposal_path}, as one JSON object and nothing else:

{{"verify_command": "<one command>", "setup": ["<command>", "..."]}}

- `verify_command` is the one shell command that, run from the repository root of a fresh checkout after the setup commands, runs the repository's test suite and exits 0 when the tests pass. Take it from the repository's own documentation, CI workflows or build files, and run it here to confirm it passes.
- `setup` is optional: at most 8 commands a fresh checkout needs first, such as installing the package with its test dependencies. Leave it out when none is needed.
- Each command is one line. Propose only commands you ran here and saw succeed.
