#!/bin/sh
set -eu

status=0
for file in $(find . -type f -name '*.md' -not -path './.git/*' -not -path './.serena/*' | sort); do
	if grep -n '[[:space:]]$' "$file"; then
		echo "$file: trailing whitespace"
		status=1
	fi
	if [ -s "$file" ] && [ "$(tail -c 1 "$file" | wc -l | tr -d ' ')" -eq 0 ]; then
		echo "$file: missing final newline"
		status=1
	fi
done

exit "$status"
