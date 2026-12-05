# ETC Eos sample files

These two files are byte-for-byte copies of `internal/services/import_eos/testdata/basic_cues.asc` and `internal/services/import_eos/testdata/unknown_directive.asc` in [lacylights-go](https://github.com/bbernstein/lacylights-go) (same owner, MIT license). Do not edit them; copy them again from lacylights-go if they need to change.

- `basic_cues.asc` imports with known counts: 2 fixtures, 5 looks, 2 cue lists, 5 cues.
- `unknown_directive.asc` gives the same six "skipped" warnings on every import (effect, submaster, partition, magic sheet, action trigger, curve).

The Import / Export spec renames each file when it uploads it, so the project it creates is named `E2E Test IE …`. That only works for Eos files, whose project name comes from the file name. A LacyLights JSON import keeps the `project.name` written inside the file, so the spec also sets that to an `E2E Test IE …` name before it uploads JSON. Either way the project is deleted by the test's own cleanup (and by global setup's `E2E Test ` cleanup as a backstop). Both use `deleteProject`, which is a soft delete: on a long-lived local backend the projects stay restorable under Deleted projects, the same as for every other spec.
