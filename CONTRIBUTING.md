# Contributing

Git and Go are required. The go tool downloads the required version of Go, so a recent version should be fine.

```sh
go build ./cmd/wagyubot
go vet ./...
go test ./...
```

Some tests are sensitive to timing and one of them compiles the program for six platforms, so tests sometimes fail spuriously on a heavily loaded machine. Try running the failing test by itself before assuming that your change is to blame. If you change a file that is specific to one platform, try `go vet` with `GOOS` set to each of darwin, linux and windows.

If you already run the bot on the same machine, set `WAGYUBOT_DIR` and `WAGYUBOT_PORT` to another folder and port so that you don't interfere with it. If you run setup, upgrade or uninstall, also set `HOME` to an empty directory. Don't test with a key that you use for anything valuable.

## How changes are reviewed

Submit a pull request to `main`. It will be checked for formatting, `go vet` will be run for macOS, Linux and Windows, and the tests will be run for all of those. Changes are reviewed by a maintainer before being accepted.

If you add functionality, add a test that will fail without it. The AI agent and the news may only hold the bot back, and we will not accept changes that allow them to do more. If you make changes to keys, signing, the installer or the hosts that the program connects to, these will be considered more carefully, and it is helpful to explain your reasons. The same applies to new dependencies, which should be minimal, well-known and worthwhile. Try to make commits atomic and give each one a single-line message.

## Add a news source

News sources are short text files in the `sources` directory. See [the README file there](sources/README.md) for guidance on how to write them and test them against the actual site. Since the bot only takes action on news if two publishers agree, it is important for reviewers to know who owns any new source.

## Releases

Each release is compiled from a clean checkout of the corresponding version tag, such as v1.2.3, and the release command enforces this. Push the version tag together with the release. Published version tags must not be moved. This allows anyone to compile the program from source and compare binaries.

```sh
git tag v1.2.3
go run ./cmd/release -version 1.2.3 <output folder>
git push origin v1.2.3
```
