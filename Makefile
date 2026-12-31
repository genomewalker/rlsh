.PHONY: build test docs
build:
	mkdir -p dist/bin
	go build -trimpath -o dist/bin/relay-shell ./cmd/relay-shell
	cargo build --locked --release --manifest-path flow/Cargo.toml
	cp flow/target/release/relay-sh dist/bin/relay-sh
	ln -sf relay-shell dist/bin/rlsh

test: build
	go test ./...
	cargo test --locked --manifest-path flow/Cargo.toml
	python3 cmd/relay-shell/test_native.py dist/bin/relay-shell
	python3 cmd/relay-shell/test_events.py dist/bin/relay-shell
	python3 cmd/relay-shell/test_zsh_compat.py dist/bin/relay-shell
	python3 cmd/relay-shell/test_compinit.py dist/bin/relay-shell
	python3 cmd/relay-shell/test_invocation.py dist/bin/relay-shell
	python3 cmd/relay-shell/test_profile.py dist/bin/relay-shell
	python3 cmd/relay-shell/test_pty.py dist/bin/relay-shell

docs:
	python3 tools/docs.py
