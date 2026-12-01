# Repository configuration JSON

`orpheus repo config get <repo> [config-name] --json` returns an object with
`repository_name` (the registered name) and `settings` (an object keyed by
setting name). A single-setting read includes only that key. For example,
`orpheus repo config get my-repo pr-draft --json` with no overrides or global
policy returns:

```json
{
  "repository_name": "my-repo",
  "settings": {
    "pr-draft": {
      "description": "Controls whether new pull requests are created as drafts by default.",
      "stored": null,
      "effective": false,
      "origin": "built-in"
    }
  }
}
```

Each entry includes a human-readable `description` and an `origin` of
`repository`, `global`, or `built-in` for the effective value. `stored` is the
repository override, or `null` if absent. `pr-draft` and
`include-pr-review-process` use JSON booleans; an explicit `false` is not unset.

Other values are strings, with one exception: the effective `summary-guidance`
is an object with `style` (`typed`, `capitalized`, or `custom`) and
`instructions` (the complete text, including any embedded newlines). For built-in
instructions, the guidance origin identifies where the style was selected.
The `summary-style` setting still reports the resolved named style when custom
instructions take precedence. The built-in `title-template` is `{{summary}}`,
which uses the publication commit subject as the PR title.

`review-pipeline` and `review-pipeline-alias.<alias>` show pipeline names, not
pipeline definitions. An all-settings read lists only configured aliases. Reading
an absent alias explicitly yields `stored: null`, `effective: null`, and
`origin: "unset"`.

A required configuration or repository resolution failure reports an error on
stderr, exits nonzero, and emits no JSON. Reads do not change configuration or
active workflows.
