# Development

```powershell
go vet ./...           # needs ui/dist (see install.md)
go test ./...          # CI also runs -race on Windows and Linux
golangci-lint run      # and with GOOS=linux
pnpm --dir ui lint; pnpm --dir ui typecheck; pnpm --dir ui test
```

- **API contract:** edit `proto/homecloud/agent/v3/agent.proto`, then `go tool -modfile=tools/go.mod buf lint`
  and `go tool -modfile=tools/go.mod buf generate` (needs `pnpm install` in `ui/`, which pins
  `protoc-gen-es`). The Buf CLI has its own tool module, `tools/go.mod`, so its dependencies stay
  out of the agent's build. Generated
  code under `gen/` and `ui/src/gen/` is committed; CI fails if it is stale or breaks the API.
- **Web app:** `pnpm --dir ui dev` serves it with hot reload and proxies the API and `/media` to
  the running agent, found through its discovery file; sign in with the code printed by
  `homecloud open`. `pnpm --dir desktop tauri dev` uses the same dev server and proxy.
- **Linux tests:** run them from WSL, where Docker runs (`cd /mnt/c/Dev/homecloud` there). Docker's
  container file system has no volume identity, so give `/tmp` a named volume:
  `docker run --rm -v ${PWD}:/src:ro -v hc-tmp:/tmp -w /src -e GOFLAGS=-buildvcs=false golang:1.27 sh -c "mkdir /work && tar -C /src --exclude=./desktop/src-tauri/target --exclude=node_modules --exclude=./.git -cf - . | tar -C /work -xf - && cd /work && go test -race ./..."`
  (`ui/dist` must exist).
- **CI** runs only the jobs whose inputs changed (Go, web, contract, desktop); a change to the
  workflow runs everything.
- **Keep the guides and their diagrams current** with every change to commands, configuration, the
  cycle or the components they show. `README.md` stays one page; the reasons go to [design.md](design.md).
