# Anchoring code from Hypothesis

These files turn a text selection into selectors and find it again later.
They come from the [Hypothesis client](https://github.com/hypothesis/client),
folder `src/annotator/anchoring`, at commit
`1c9d82c8beed244d42cb2f685ae17fdf4824ad70`, under the BSD 2-Clause licence in
`LICENSE`.

| File | Change from the original |
| --- | --- |
| `text-range.ts`, `trim-range.ts`, `match-quote.ts`, `rendered-text.ts` | None, apart from a first line that turns off our stricter type checks |
| `anchors.ts` | Cut down from `types.ts`: see the note at its top |

`match-quote.ts` uses the `approx-string-match` package (MIT), which is
installed from npm.

To update, copy the files again from a newer commit, reapply the changes
described at the top of `anchors.ts`, and update the commit above.
