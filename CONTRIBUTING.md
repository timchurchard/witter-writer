# Contributing

Thanks for wanting to help. Small fixes are welcome; for anything larger, open an issue first so we can agree on the approach.

## Licence of contributions

Witter Writer is licensed under the AGPL-3.0-or-later. The project owner, Timothy Churchard, may also offer the software under other licences, for example for a commercial hosted service.

So that this stays possible, by submitting a contribution you agree that:

1. You wrote it, or you have the right to submit it under these terms.
2. You license it to the project under the AGPL-3.0-or-later, and you also grant Timothy Churchard a perpetual, worldwide, non-exclusive, royalty-free, irrevocable licence to use, modify, sublicense and distribute it under any licence, including proprietary ones.
3. You keep the copyright in your contribution.

Sign off each commit to confirm this (`git commit -s`), which adds a `Signed-off-by:` line with your name and email.

## Before you open a pull request

```sh
gofmt -l .                 # should print nothing
go vet ./... && go test ./... -race
```
