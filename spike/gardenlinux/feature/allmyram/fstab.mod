#!/usr/bin/env bash
# /usr on its own ext4 partition, mounted read-only: the gardener feature's
# fstab.mod as Garden Linux 2150.15.0 ships it (the _readonly flag that did
# this for the whole root was removed in 2024). The builder's makepart lays
# partitions out deepest first, so / stays the last one and can still grow.
set -Eeuo pipefail

currentfstab="$(cat)"

if [ -n "$currentfstab" ]; then
	sed '/^[^[:space:]]\+[[:space:]]\+\/usr[[:space:]]\+/d' <<< "$currentfstab"
	printf "LABEL=USR          /usr         ext4      ro\n"
fi
