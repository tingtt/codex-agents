#!/bin/sh
set -eu

find . -type f -name '*.md' -not -path './.git/*' -not -path './.serena/*' -exec sed -i.bak -e 's/[[:space:]]*$//' {} +
find . -type f -name '*.md.bak' -delete
