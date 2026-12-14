# TODO

1. Show which specific file is damaged when an index contains multiple files
2. Multi-file selection and adding them to a single index, with the ability to set the index file name
3. Cancel a running task individually (`x` on the selected index) — now the only way out is quitting the app, which cancels everything
4. Recursive scan of subdirectories to discover and register PAR2 sets not yet in the database (indexes are only learned for directories visited by hand)
5. Explain a failed repair when damage exceeds redundancy: show how much data is damaged vs. how much parity the set has, instead of a generic error line
