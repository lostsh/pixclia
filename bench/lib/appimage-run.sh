#!/usr/bin/env bash
# appimage-run.sh ROOT PROG ARGS... — run PROG from an extracted AppImage
# (squashfs-root) headless, without FUSE and without the GTK theme hooks.
root=$1 prog=$2
shift 2
export APPDIR=$root
export LANG=C.UTF-8 LC_ALL=C.UTF-8
export GIO_EXTRA_MODULES=$root/usr/lib/gio/modules
export XDG_DATA_DIRS="$root/usr/share:/usr/share"
exec "$root/usr/bin/$prog" "$@"
