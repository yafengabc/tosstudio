# Third-party notices

tosstudio is built from Go modules whose licenses remain with their authors.
The two direct dependencies are:

| module | license |
|---|---|
| `modernc.org/tk9.0` (and its libtcl9.0/libtk9.0 ports) | BSD-3-Clause |
| `go.bug.st/serial` | BSD-3-Clause |

Their transitive dependencies keep their own licenses; `go list -m all` and
the module cache hold the exact versions and license files used by a build.
