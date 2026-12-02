#!/usr/bin/env python3
"""Draft a repository's root AGENTS.md through one sandboxed model job.

The factory supplies the operator-facing instructions in a staged input file.
The model may inspect the repository and run its own commands inside the
sandbox, but it writes only the fixed scratch outputs below. The Go caller
copies the AGENTS.md draft to its candidate directory after the job exits
successfully.

With --proposal-out the model also writes a proposal for a .factory.yml with
no verify command: a JSON object of `verify_command` and optional `setup`
(and `excluded`, the tests its verify command deselects).
Without --out it writes only that proposal (the repository has its
AGENTS.md). A job that exits 0 with no proposal file is not an error: the Go
caller names that, and may run the job again with --proposal-feedback, the
reason the first run left none usable. With --repair-file the job is
onboarding's setup agent: the file is the failed baseline check of the
current proposal (the commands, the record's structural fields, the end of
the log), and the model revises the proposal. This script checks nothing
else; the Go caller parses the file, and runs nothing from it outside a
sandbox.
"""

from __future__ import annotations

import os
import argparse
import json
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import build_app  # noqa: E402
import harness_adapters  # noqa: E402
import prompt_templates  # noqa: E402

DRAFT_RELATIVE_PATH = Path(".factory-agents-draft") / "AGENTS.md"
PROPOSAL_RELATIVE_PATH = Path(".factory-agents-draft") / "factory-proposal.json"
CONTEXT_MAX_BYTES = 16 * 1024
INVENTORY_MAX_LINES = 300

DRAFT_INSTRUCTIONS = prompt_templates.load("draft_agents", ("instructions", "draft_path", "context", "proposal"))
PROPOSAL_INSTRUCTIONS = prompt_templates.load("draft_agents.proposal", ("proposal_path",))
PROPOSAL_RETRY_INSTRUCTIONS = prompt_templates.load("draft_agents.proposal_retry", ("reason",))
PROPOSAL_ONLY_INSTRUCTIONS = prompt_templates.load("draft_agents.proposal_only", ("proposal", "context"))
REPAIR_INSTRUCTIONS = prompt_templates.load(
	"draft_agents.repair",
	("verify_command", "setup", "exit_code", "cause", "data"),
)

# The markers that quote the repository's output in the repair prompt; data
# that holds either is altered so it cannot end or open the quote.
REPAIR_DATA_MARKERS = ("<<<BASELINE LOG", "BASELINE LOG>>>")

# REPAIR_FIELDS is every key repair.json must hold, with its type.
REPAIR_FIELDS: dict[str, type] = {
	"verify_command": str,
	"setup": list,
	"exit_code": int,
	"failing_tests": list,
	"failing_count": int,
	"cause": str,
	"cause_detail": str,
	"setup_failed": str,
	"left_out_of_scope": list,
	"log_tail": str,
}


def load_repair(path: Path) -> dict:
	"""The failed baseline check in repair.json. A list field that is null
	is read as an empty list. Raises ValueError naming the first required
	field that is missing or of the wrong type."""
	data = json.loads(path.read_text(encoding="utf-8"))
	if not isinstance(data, dict):
		raise ValueError(f"{path.name}: not a JSON object")
	for key, kind in REPAIR_FIELDS.items():
		if key not in data:
			raise ValueError(f"{path.name}: missing field {key}")
		value = data[key]
		if value is None and kind is list:
			value = data[key] = []
		if not isinstance(value, kind) or (kind is int and isinstance(value, bool)):
			raise ValueError(f"{path.name}: field {key} is not a {kind.__name__}")
	return data


def neutralise_markers(text: str) -> str:
	"""text with every repair-prompt marker broken, so it stays inside the quote."""
	for marker in REPAIR_DATA_MARKERS:
		text = text.replace(marker, marker.replace("BASELINE LOG", "BASELINE-LOG"))
	return text


def repair_section(repair: dict) -> str:
	"""The setup agent's part of the prompt for the failed check repair: the
	factory's own fields in the open, everything read from the repository's
	output (failing test names, the cause's detail, the failed setup command,
	the paths the commands left, the log) inside the quote."""
	failing = ", ".join(str(t) for t in repair["failing_tests"]) or "none named"
	if repair["failing_count"] > len(repair["failing_tests"]):
		failing += f" ({repair['failing_count']} in all)"
	data = "\n".join((
		f"failing tests: {failing}",
		f"cause detail: {repair['cause_detail'] or 'none'}",
		f"setup command that failed: {repair['setup_failed'] or 'none'}",
		"paths the commands left that the repository does not ignore: " + (", ".join(str(p) for p in repair["left_out_of_scope"]) or "none"),
		"log:",
		repair["log_tail"],
	))
	return REPAIR_INSTRUCTIONS.format(
		verify_command=repair["verify_command"],
		setup="; ".join(str(c) for c in repair["setup"]) or "none",
		exit_code=repair["exit_code"],
		cause=repair["cause"] or "none recognised",
		data=neutralise_markers(data),
	)


def read_capped(path: Path) -> str | None:
	if not path.is_file():
		return None
	with path.open("rb") as handle:
		data = handle.read(CONTEXT_MAX_BYTES + 1)
	truncated = len(data) > CONTEXT_MAX_BYTES
	text = data[:CONTEXT_MAX_BYTES].decode(errors="replace")
	if truncated:
		text += f"\n\n[... {path.name} truncated at {CONTEXT_MAX_BYTES // 1024}KB ...]"
	return text


def repository_context(workspace: Path) -> str:
	sections: list[str] = []
	for name in ("AGENTS.md", "README.md", "CONTRIBUTING.md", "Makefile", "go.mod", "package.json", "pyproject.toml"):
		text = read_capped(workspace / name)
		if text:
			sections.append(f"### {name}\n\n{text}")
	result = build_app.sh(["git", "ls-files"], cwd=workspace)
	if result.returncode == 0:
		lines = result.stdout.splitlines()
		shown = lines[:INVENTORY_MAX_LINES]
		inventory = "\n".join(shown)
		if len(lines) > INVENTORY_MAX_LINES:
			inventory += f"\n... ({len(lines) - INVENTORY_MAX_LINES} more files not shown)"
		sections.append("### Tracked file inventory\n\n```\n" + inventory + "\n```")
	else:
		paths = []
		for path in sorted(workspace.rglob("*")):
			relative = path.relative_to(workspace)
			if ".git" in relative.parts or ".factory-agents-draft" in relative.parts or not path.is_file():
				continue
			paths.append(relative.as_posix())
			if len(paths) >= INVENTORY_MAX_LINES:
				break
		sections.append("### Repository file inventory\n\n```\n" + "\n".join(paths) + "\n```")
	return "\n\n".join(sections) or "No repository context was available; inspect the workspace directly."


def build_prompt(
	instructions: str,
	workspace: Path,
	draft_path: Path | None,
	proposal_path: Path | None = None,
	proposal_feedback: str | None = None,
	repair: dict | None = None,
) -> str:
	"""The model's prompt: draft AGENTS.md at draft_path, and the proposal at
	proposal_path when given; with no draft_path, the proposal alone. With
	proposal_feedback, the proposal section opens with why an earlier run left
	none usable; with repair, it ends with the failed baseline check to
	repair."""
	proposal = PROPOSAL_INSTRUCTIONS.format(proposal_path=str(proposal_path)) if proposal_path else ""
	if proposal and proposal_feedback:
		proposal = PROPOSAL_RETRY_INSTRUCTIONS.format(reason=proposal_feedback.strip()) + proposal
	if proposal and repair is not None:
		proposal += repair_section(repair)
	context = repository_context(workspace)
	if draft_path is None:
		return PROPOSAL_ONLY_INSTRUCTIONS.format(proposal=proposal, context=context)
	return DRAFT_INSTRUCTIONS.format(
		instructions=instructions.strip(),
		draft_path=str(draft_path),
		context=context,
		proposal=proposal,
	)


def copy_output(source: Path, out_path: Path) -> None:
	if out_path != source:
		out_path.parent.mkdir(parents=True, exist_ok=True)
		out_path.write_text(source.read_text(encoding="utf-8"), encoding="utf-8")


def run_draft(
	workspace: Path,
	instructions_path: Path,
	out_path: Path | None,
	timeout_minutes: int,
	thinking: str | None = None,
	adapter=build_app.DEFAULT_ADAPTER,
	proposal_out: Path | None = None,
	proposal_feedback: str | None = None,
	repair: dict | None = None,
) -> int:
	instructions = instructions_path.read_text(encoding="utf-8")
	draft_path = workspace / DRAFT_RELATIVE_PATH
	proposal_path = workspace / PROPOSAL_RELATIVE_PATH
	prompt = build_prompt(
		instructions, workspace,
		DRAFT_RELATIVE_PATH if out_path is not None else None,
		PROPOSAL_RELATIVE_PATH if proposal_out is not None else None,
		proposal_feedback,
		repair,
	)
	session_dir = workspace / ".factory-agents-draft" / "session"
	session_dir.mkdir(parents=True, exist_ok=True)
	build_app.saved_prompts.save_prompt(session_dir, "draft-agents", prompt)
	command = adapter.invocation(
		workspace,
		prompt=prompt,
		session_dir=session_dir,
		continue_session=False,
		thinking=thinking,
	)
	try:
		result = build_app.sh(command, cwd=workspace, timeout=timeout_minutes * 60, env=harness_adapters.child_env(adapter, dict(os.environ)))
	except subprocess.TimeoutExpired as exc:
		partial_stdout = exc.stdout
		if isinstance(partial_stdout, bytes):
			partial_stdout = partial_stdout.decode(errors="replace")
		hint = build_app.agent_exit_hint(adapter.parse(partial_stdout or ""), exc.stderr, adapter.stderr_noise)
		message = f"draft_agents: agent timed out after {timeout_minutes} minutes"
		if hint:
			message += f": {hint}"
		print(message, file=sys.stderr)
		return 2
	if result.returncode != 0:
		hint = build_app.agent_exit_hint(adapter.parse(result.stdout), result.stderr, adapter.stderr_noise)
		message = f"draft_agents: agent exited {result.returncode}"
		if hint:
			message += f": {hint}"
		print(message, file=sys.stderr)
		return 2
	if out_path is not None:
		if not draft_path.is_file() or not draft_path.read_text(encoding="utf-8").strip():
			print("draft_agents: agent exited 0 but wrote no AGENTS.md draft", file=sys.stderr)
			return 2
		copy_output(draft_path, out_path)
	if proposal_out is not None:
		if proposal_path.is_file() and proposal_path.read_text(encoding="utf-8").strip():
			copy_output(proposal_path, proposal_out)
		# No file is not a job failure: the Go caller names it and asks once more.
	return 0


def main() -> int:
	parser = argparse.ArgumentParser(description=__doc__)
	parser.add_argument("--workspace", required=True, type=Path)
	parser.add_argument("--instructions", required=True, type=Path)
	parser.add_argument("--out", type=Path, default=None, help="where the AGENTS.md draft goes; omitted, none is drafted")
	parser.add_argument("--proposal-out", type=Path, default=None, help="where the verify command proposal goes; omitted, none is asked for")
	parser.add_argument("--proposal-feedback", default=None, help="why an earlier run left no usable proposal; the prompt carries it")
	parser.add_argument("--repair-file", type=Path, default=None, help="the failed baseline check (repair.json) of the proposal to revise")
	parser.add_argument("--timeout-minutes", type=int, default=10)
	parser.add_argument("--thinking", choices=build_app.THINKING_LEVELS, default=None)
	parser.add_argument("--harness", choices=sorted(harness_adapters.ADAPTERS), default="pi")
	args = parser.parse_args()
	if args.out is None and args.proposal_out is None:
		parser.error("one of --out and --proposal-out is required")
	repair = None
	if args.repair_file is not None:
		if args.proposal_out is None:
			parser.error("--repair-file needs --proposal-out")
		try:
			repair = load_repair(args.repair_file)
		except (OSError, ValueError) as exc:
			parser.error(f"--repair-file: {exc}")
	adapter = harness_adapters.get(args.harness)
	adapter.prepare()
	return run_draft(
		args.workspace.resolve(), args.instructions.resolve(), args.out,
		args.timeout_minutes, thinking=args.thinking, adapter=adapter,
		proposal_out=args.proposal_out, proposal_feedback=args.proposal_feedback,
		repair=repair,
	)


if __name__ == "__main__":
	sys.exit(main())
