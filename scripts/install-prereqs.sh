#!/bin/sh
# install-prereqs.sh: `make install`'s first step. On macOS it installs, with
# Homebrew, the tools the rest of the install needs and this machine lacks,
# links Docker's buildx plugin for image builds and automatic toolchain
# derivation, and starts Docker, so a new Mac needs no `brew install` or
# `colima start` line first. On Linux it installs nothing and runs no sudo,
# even with Homebrew on PATH: it names each missing tool and where to get it.
#
#   Tool                  macOS: formula     Linux: named source        Missing when
#   go                    go                 go.dev                     the command is not on PATH
#   python3, git          python git         apt-get                    the command is not on PATH
#   git 2.41 or later     git                the distribution's git     git on PATH is older than 2.41
#   gh                    gh                 GitHub CLI's Linux page    the command is not on PATH
#   npm (the console)     node               nodejs.org                 the command is not on PATH
#   docker (the CLI)      docker             Docker's apt repository    the command is not on PATH
#   docker buildx         docker-buildx      Docker's apt repository    `docker buildx version` fails
#   docker compose        -                  Docker's apt repository    Linux, and `docker compose version` fails
#   a Docker daemon       colima             colima (QEMU, /dev/kvm)    colima is not on PATH
#   terminal-notifier     terminal-notifier  -                          macOS, and the command is not on PATH
#   qemu (the VM)         qemu               -                          macOS 12, and qemu-img is not on PATH
#
# A Mac older than macOS 12 is refused before anything is installed. From
# macOS 13 the Docker VM uses Apple's Virtualization framework (colima
# --vm-type vz); on macOS 12 it runs under QEMU, and qemu is installed.
#
# On Linux the Docker daemon runs in colima's VM, as on a Mac: sandboxes do
# not run on Docker Engine on the host (factoryd refuses that backend), so
# colima is required there too. The docker CLI and its plugins come from
# Docker's own apt repository (https://docs.docker.com/engine/install/ubuntu/):
# docker-ce-cli, docker-buildx-plugin and docker-compose-plugin. The
# distribution's docker.io package and the snap are not named: they can lack
# the buildx plugin or Compose v2, which the image builds and compose
# services need.
#
# git 2.41 is the oldest git a build runs on (the size of every change is
# measured with `git --attr-source`). Apple's git on macOS 12 is 2.37: with
# Homebrew, `brew install git` is run for a git older than that, and the git
# found first on PATH afterwards must meet it, else the one-line PATH fix is
# printed and the step fails. A git whose version cannot be read is left as it
# is (factoryd doctor reports it).
#
# terminal-notifier is what makes a desktop notification's click open the
# request it is about. It is optional: without Homebrew, or when its install
# fails, the install goes on and the banner has no click. Once installed it is
# launched as an application one time, which is what makes macOS list it
# under Notifications and ask to allow it.
#
# colima is installed whenever it is missing, also beside a docker CLI that
# another daemon came with (Docker Desktop, another VM): sandboxes run only on
# colima, so any other daemon would be refused at the first launch. That
# daemon is left running and its context is not changed. Nothing is upgraded
# or removed, and a tool already on PATH is left as it is, whatever installed
# it.
#
# On a Mac with colima, Docker is buildgate's own Colima VM, profile
# buildgate (docker context colima-buildgate, which a new session config
# pins as docker_context): `factoryd docker-context -ensure-vm` creates it
# sized for the Mac (an eighth of its memory, 4 to 12 GiB; a quarter of its
# CPUs, 2 to 8; 100 GiB disk), or starts it, only when the Mac has the VM's
# memory plus 6 GiB available. It never changes the docker CLI's current
# context or any other Colima profile; an existing config that sets no
# docker_context gets one line on how to pin, and the default profile is
# started only when it is the current context and its Docker does not
# answer. A Mac never runs a plain `colima start`. Elsewhere Docker not answering is started only through
# colima, when colima is on PATH: `colima start` for a VM that already exists
# (its own settings), else `colima start --memory 4`. FACTORYD_AUTOSTART=0
# turns the start off, as it does for factoryd's own. Any other Docker is the
# operator's to start; this never starts dockerd. `make install` stops at the
# image build and says so.
#
# Without Homebrew on macOS, and always on Linux, it installs nothing: it
# names what is missing and fails, unless only npm is, which costs the console
# alone (`make install` then serves the placeholder page).
set -eu

missing=""
want() { missing="$missing $1"; }
have() { command -v "$1" >/dev/null 2>&1; }

# git_old succeeds when the git on PATH reports a version older than 2.41.
git_old() {
	have git || return 1
	out="$(git version 2>/dev/null || true)"
	case "$out" in "git version "[0-9]*.[0-9]*) ;; *) return 1 ;; esac
	version="${out#git version }"
	major="${version%%.*}"
	rest="${version#*.}"
	minor="${rest%%.*}"
	case "$major$minor" in *[!0-9]*) return 1 ;; esac
	[ "$major" -lt 2 ] || { [ "$major" -eq 2 ] && [ "$minor" -lt 41 ]; }
}

# Homebrew installs the buildx plugin outside Docker's plugin directory;
# link it there when Docker does not find it.
link_buildx() {
	have docker && have brew || return 0
	docker buildx version >/dev/null 2>&1 && return 0
	plugin="$(brew --prefix)/lib/docker/cli-plugins/docker-buildx"
	[ -x "$plugin" ] || return 0
	mkdir -p "$HOME/.docker/cli-plugins"
	ln -sf "$plugin" "$HOME/.docker/cli-plugins/docker-buildx"
	echo "Linked docker buildx: ~/.docker/cli-plugins/docker-buildx"
}

# Linux: names each missing tool, one line each with where to get it, and
# fails, unless only npm is missing. Installs nothing.
linux_lines=""
need() { linux_lines="$linux_lines  $1
"; }
linux_prereqs() {
	have go || need "go: https://go.dev/doc/install"
	have python3 || need "python3: sudo apt-get install python3"
	have gh || need "gh: https://github.com/cli/cli/blob/trunk/docs/install_linux.md"
	have git || need "git: sudo apt-get install git"
	if git_old; then
		need "git 2.41 or later (the git on PATH is older: $(git version)): the distribution's newer git, or https://git-scm.com/download/linux"
	fi
	docker_packages=""
	if ! have docker; then
		docker_packages="docker-ce-cli docker-buildx-plugin docker-compose-plugin"
		need "docker, docker buildx and docker compose: Docker's apt repository"
	else
		if ! docker buildx version >/dev/null 2>&1; then
			docker_packages="docker-buildx-plugin"
			need "docker buildx: Docker's apt repository"
		fi
		if ! docker compose version >/dev/null 2>&1; then
			docker_packages="${docker_packages:+$docker_packages }docker-compose-plugin"
			need "docker compose (the Compose v2 plugin): Docker's apt repository"
		fi
	fi
	have colima || need "colima (sandboxes run in its VM; it needs QEMU and /dev/kvm): https://github.com/abiosoft/colima#installation"
	if [ -z "$linux_lines" ]; then
		have npm || echo "npm not installed -- factoryd will serve the console placeholder page (Node 20+ from https://nodejs.org builds the console)" >&2
		return 0
	fi
	have npm || need "npm (Node 20+, for the console): https://nodejs.org"
	echo "make install needs these, and installs nothing itself on Linux:" >&2
	printf '%s' "$linux_lines" >&2
	if [ -n "$docker_packages" ]; then
		echo "Docker's apt repository: add it as https://docs.docker.com/engine/install/ubuntu/ says, then: sudo apt-get install $docker_packages (not the distribution's docker.io or the snap)" >&2
	fi
	echo "Install them, then re-run 'make install'." >&2
	exit 1
}

os="$(uname -s 2>/dev/null || true)"

if [ "$os" = Linux ]; then
	linux_prereqs
else
	# buildgate's Docker VM runs on Colima: under Apple's Virtualization
	# framework from macOS 13, under QEMU on macOS 12 (which needs qemu).
	# Older is refused before anything is installed.
	if have sw_vers; then
		macos="$(sw_vers -productVersion)"
		case "${macos%%.*}" in
		'' | *[!0-9]*) ;;
		*)
			if [ "${macos%%.*}" -lt 12 ]; then
				echo "buildgate needs macOS 12 or later: its Docker VM runs on Colima, which this Mac's macOS $macos cannot run" >&2
				exit 1
			fi
			if [ "${macos%%.*}" -lt 13 ]; then
				have qemu-img || want qemu
			fi
			;;
		esac
	fi
	have go || want go
	have python3 || want python
	have gh || want gh
	have git || want git
	have npm || want node
	link_buildx # a formula already installed needs only its link
	if ! have docker; then
		want docker
		want docker-buildx
	elif ! docker buildx version >/dev/null 2>&1; then
		want docker-buildx
	fi
	have colima || want colima
	missing="${missing# }"

	if [ -n "$missing" ]; then
		if ! have brew; then
			if [ "$missing" = node ]; then
				echo "npm not installed and no Homebrew to install it with -- factoryd will serve the console placeholder page" >&2
				exit 0
			fi
			echo "make install needs these, and found no Homebrew (https://brew.sh) to install them with: $missing" >&2
			case " $missing " in *" colima "*)
				echo "colima is required even beside Docker Desktop: sandboxes run only in colima's VM (https://github.com/abiosoft/colima#installation)." >&2 ;;
			esac
			echo "Install Homebrew or the tools themselves, then re-run 'make install'." >&2
			exit 1
		fi
		echo "Installing missing tools: brew install $missing"
		# shellcheck disable=SC2086 # one argument per formula
		brew install $missing
	fi

	link_buildx

	# Homebrew's bin directory is usually ahead of /usr/bin, but not always:
	# the git first on PATH must meet the floor.
	if git_old; then
		if ! have brew; then
			echo "make install needs git 2.41 or later (the git on PATH is $(git version)) and found no Homebrew (https://brew.sh) to install it with. Install a newer git and put it first on PATH, then re-run 'make install'." >&2
			exit 1
		fi
		echo "Installing git 2.41 or later: brew install git"
		brew install git
		hash -r 2>/dev/null || true
		if git_old; then
			echo "git on PATH is still $(git version), older than 2.41. Put Homebrew's git first: echo 'export PATH=\"$(brew --prefix)/bin:\$PATH\"' >> ~/.zprofile && exec \$SHELL -l, then re-run 'make install'." >&2
			exit 1
		fi
	fi
fi

if [ "$os" = Darwin ] && ! have terminal-notifier; then
	if have brew && brew install terminal-notifier; then
		echo "Installed terminal-notifier: a notification's click opens the request it is about."
		# macOS lists an application under Notifications, and asks to allow
		# it, only once it has been launched as an application: running the
		# command from a shell is refused without a word to the operator.
		app="$(brew --prefix 2>/dev/null || true)/opt/terminal-notifier/terminal-notifier.app"
		if [ -d "$app" ] && have open && open -n "$app" --args -title Buildgate -message "Allow notifications from terminal-notifier, so a click opens the request."; then
			echo "macOS asks once to allow its notifications: choose Allow, or turn it on under System Settings -> Notifications -> terminal-notifier. 'factoryd doctor -notify-test' sends one banner to check."
		else
			echo "macOS shows nothing from it until it is allowed: 'factoryd doctor -notify-test' says how."
		fi
	else
		echo "terminal-notifier not installed -- desktop notifications will have no click ('brew install terminal-notifier' adds it)" >&2
	fi
fi

# On a Mac, buildgate's own Colima VM: factoryd sizes, creates or starts it
# (`factoryd docker-context -ensure-vm`, the code `factoryd doctor -fix`
# runs). With an existing config that sets no docker_context it says so and
# how to pin, and starts colima's default profile only when that exists and
# is stopped, after the same memory checks.
# A Mac never takes the plain `colima start` below: without go there is no
# factoryd to size and check the VM, so it only says what to run.
if [ "${FACTORYD_AUTOSTART:-}" != 0 ] && [ "$os" = Darwin ] && have docker && have colima; then
	if have go; then
		go run ./cmd/factoryd docker-context -ensure-vm >/dev/null || exit 1
	else
		echo "Docker VM not started: without go, run 'factoryd docker-context -ensure-vm' (or 'factoryd doctor -fix') once factoryd is installed" >&2
	fi
fi

if [ "$os" != Darwin ] && [ "${FACTORYD_AUTOSTART:-}" != 0 ] && have docker && have colima && ! docker info >/dev/null 2>&1; then
	if [ -e "${COLIMA_HOME:-$HOME/.colima}/default/colima.yaml" ]; then
		echo "Starting Docker: colima start"
		colima start
	else
		echo "Starting Docker: colima start --memory 4"
		colima start --memory 4
	fi
fi
