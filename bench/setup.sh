#!/usr/bin/env bash
# bench/setup.sh — install the competitor tools into bench/.tools/ and record
# their exact versions in bench/.tools/versions.tsv.
#
#   bench/setup.sh            # install pinned versions (idempotent)
#   LATEST=1 bench/setup.sh   # resolve the latest GitHub releases instead
#   bench/setup.sh --check    # only verify + print versions, no downloads
#
# Installed:
#   darktable   official AppImage, extracted (no FUSE)    -> .tools/darktable/
#   RawTherapee official AppImage, extracted               -> .tools/rawtherapee/
#   ImageMagick 7 portable static Linux build              -> .tools/im7/
#   libvips     Debian apt (libvips-tools)                 -> /usr/bin/vips
#   LibRaw      an existing LibRaw build (LIBRAW_DIR, default /usr/local)
#   GNU time, GNU parallel, hyperfine (apt) for measurement
set -euo pipefail

BENCH=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
TOOLS=${BENCH_TOOLS:-$BENCH/.tools}
DL=$TOOLS/dl
mkdir -p "$TOOLS" "$DL"

DT_VERSION=${DT_VERSION:-5.6.2}
RT_VERSION=${RT_VERSION:-5.13}
IM_VERSION=${IM_VERSION:-7.1.2-36}
PYVIPS_VERSION=${PYVIPS_VERSION:-3.2.0}
RAWPY_VERSION=${RAWPY_VERSION:-0.28.0}
PILLOW_VERSION=${PILLOW_VERSION:-13.0.0}
RAWPY_ENV=$TOOLS/rawpy-$RAWPY_VERSION
LIBRAW_DIR=${LIBRAW_DIR:-/usr/local}
CHECK_ONLY=0
[[ ${1:-} == --check ]] && CHECK_ONLY=1

log() { printf '[setup] %s\n' "$*" >&2; }

latest() { # owner/repo -> tag
	curl -fsSL "https://api.github.com/repos/$1/releases/latest" |
		sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1
}

if [[ ${LATEST:-0} == 1 && $CHECK_ONLY == 0 ]]; then
	DT_VERSION=$(latest darktable-org/darktable | sed 's/^release-//')
	RT_VERSION=$(latest RawTherapee/RawTherapee)
	IM_VERSION=$(latest ImageMagick/ImageMagick)
	log "latest: darktable $DT_VERSION, RawTherapee $RT_VERSION, ImageMagick $IM_VERSION"
fi

fetch() { # url dest
	if [[ ! -s $2 ]]; then
		log "downloading $1"
		curl -fsSL --retry 3 -o "$2.part" "$1"
		mv "$2.part" "$2"
	fi
}

extract_appimage() { # file destdir
	local f=$1 dest=$2 tmp
	[[ -d $dest/squashfs-root ]] && return 0
	tmp=$(mktemp -d "$TOOLS/extract.XXXX")
	chmod +x "$f"
	# --appimage-extract runs the AppImage runtime without FUSE.
	(cd "$tmp" && "$f" --appimage-extract >/dev/null)
	mkdir -p "$dest"
	mv "$tmp/squashfs-root" "$dest/squashfs-root"
	rmdir "$tmp"
}

apt_need=()
if [[ $CHECK_ONLY == 0 ]]; then
	command -v /usr/bin/time >/dev/null || apt_need+=(time)
	command -v parallel >/dev/null || apt_need+=(parallel)
	command -v hyperfine >/dev/null || apt_need+=(hyperfine)
	command -v vips >/dev/null || apt_need+=(libvips-tools)
	command -v convert >/dev/null || apt_need+=(imagemagick)
	command -v xz >/dev/null || apt_need+=(xz-utils)
	# darktable/RawTherapee AppImages expect the host's libwayland-client.
	ldconfig -p | grep -q libwayland-client.so.0 || apt_need+=(libwayland-client0)
	# ...and these (lut3d module links libdrm via its gmic/GL deps).
	ldconfig -p | grep -q libdrm.so.2 || apt_need+=(libdrm2)
	ldconfig -p | grep -q libgbm.so.1 || apt_need+=(libgbm1)
	ldconfig -p | grep -q libX11-xcb.so.1 || apt_need+=(libx11-xcb1)
	ldconfig -p | grep -q libasound.so.2 || apt_need+=(libasound2)
	ldconfig -p | grep -q libusb-1.0.so.0 || apt_need+=(libusb-1.0-0)
	# pyvips (ABI mode) needs cffi; libvips itself comes from libvips42.
	python3 -c 'import cffi' 2>/dev/null || apt_need+=(python3-cffi)
	if ((${#apt_need[@]})); then
		log "apt install ${apt_need[*]}"
		apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "${apt_need[@]}" >/dev/null
	fi

	# darktable
	if [[ ! -x $TOOLS/darktable/squashfs-root/AppRun || $(cat "$TOOLS/darktable/VERSION" 2>/dev/null) != "$DT_VERSION" ]]; then
		rm -rf "$TOOLS/darktable"
		f=$DL/Darktable-$DT_VERSION-x86_64.AppImage
		fetch "https://github.com/darktable-org/darktable/releases/download/release-$DT_VERSION/Darktable-$DT_VERSION-x86_64.AppImage" "$f"
		extract_appimage "$f" "$TOOLS/darktable"
		echo "$DT_VERSION" >"$TOOLS/darktable/VERSION"
	fi

	# RawTherapee
	if [[ ! -d $TOOLS/rawtherapee/squashfs-root || $(cat "$TOOLS/rawtherapee/VERSION" 2>/dev/null) != "$RT_VERSION" ]]; then
		rm -rf "$TOOLS/rawtherapee"
		f=$DL/RawTherapee_${RT_VERSION}_x86_64_release.AppImage
		fetch "https://github.com/RawTherapee/RawTherapee/releases/download/$RT_VERSION/RawTherapee_${RT_VERSION}_x86_64_release.AppImage" "$f"
		extract_appimage "$f" "$TOOLS/rawtherapee"
		echo "$RT_VERSION" >"$TOOLS/rawtherapee/VERSION"
	fi

	# ImageMagick 7 (portable, statically linked, Q16 HDRI = IM7 default build)
	if [[ ! -x $TOOLS/im7/magick || $(cat "$TOOLS/im7/VERSION" 2>/dev/null) != "$IM_VERSION" ]]; then
		rm -rf "$TOOLS/im7"
		f=$DL/ImageMagick-$IM_VERSION-portable-Q16-HDRI-linux-x64.tar.xz
		fetch "https://github.com/ImageMagick/ImageMagick/releases/download/$IM_VERSION/ImageMagick-$IM_VERSION-portable-Q16-HDRI-linux-x64.tar.xz" "$f"
		mkdir -p "$TOOLS/im7.tmp"
		tar -xJf "$f" -C "$TOOLS/im7.tmp"
		m=$(find "$TOOLS/im7.tmp" -type f -name magick | head -1)
		[[ -n $m ]] || { log "no magick binary in $f"; exit 1; }
		mv "$(dirname "$m")" "$TOOLS/im7"
		rm -rf "$TOOLS/im7.tmp"
		echo "$IM_VERSION" >"$TOOLS/im7/VERSION"
	fi

	# pyvips: pure-Python binding (ABI mode) to the apt libvips, so the T4/T5
	# libvips rows run one lazy pipeline instead of a chain of CLI processes.
	if [[ ! -d $TOOLS/pyvips/pyvips || $(cat "$TOOLS/pyvips/VERSION" 2>/dev/null) != "$PYVIPS_VERSION" ]]; then
		rm -rf "$TOOLS/pyvips"
		f=$DL/pyvips-$PYVIPS_VERSION.tar.gz
		fetch "https://files.pythonhosted.org/packages/source/p/pyvips/pyvips-$PYVIPS_VERSION.tar.gz" "$f"
		mkdir -p "$TOOLS/pyvips.tmp"
		tar -xzf "$f" -C "$TOOLS/pyvips.tmp"
		mkdir -p "$TOOLS/pyvips"
		mv "$TOOLS/pyvips.tmp/pyvips-$PYVIPS_VERSION/pyvips" "$TOOLS/pyvips/pyvips"
		rm -rf "$TOOLS/pyvips.tmp"
		echo "$PYVIPS_VERSION" >"$TOOLS/pyvips/VERSION"
	fi

	# rawpy: Python bindings to LibRaw (its wheels bundle their own LibRaw),
	# with Pillow for the JPEG, in a private virtual environment per version.
	if [[ ! -x $RAWPY_ENV/bin/python ]]; then
		if command -v uv >/dev/null 2>&1; then
			uv venv -q "$RAWPY_ENV"
			uv pip install -q --python "$RAWPY_ENV/bin/python" "rawpy==$RAWPY_VERSION" "pillow==$PILLOW_VERSION" numpy
		else
			python3 -m venv "$RAWPY_ENV"
			"$RAWPY_ENV/bin/pip" install -q "rawpy==$RAWPY_VERSION" "pillow==$PILLOW_VERSION" numpy
		fi
	fi
fi

# --- wrappers: stable entry points used by tasks.tsv -----------------------
mkdir -p "$TOOLS/bin"
DTROOT=$TOOLS/darktable/squashfs-root
RTROOT=$TOOLS/rawtherapee/squashfs-root

# darktable-cli inside the AppImage: run through the AppImage's own launcher
# environment. The AppRun sets LD_LIBRARY_PATH etc; it dispatches on argv0 /
# first argument. We call the binary with the AppImage libs directly.
cat >"$TOOLS/bin/darktable-cli" <<EOF
#!/usr/bin/env bash
# wrapper generated by bench/setup.sh
export APPDIR="$DTROOT"
exec "$BENCH/lib/appimage-run.sh" "$DTROOT" darktable-cli "\$@"
EOF
cat >"$TOOLS/bin/rawtherapee-cli" <<EOF
#!/usr/bin/env bash
# wrapper generated by bench/setup.sh
export APPDIR="$RTROOT"
exec "$BENCH/lib/appimage-run.sh" "$RTROOT" rawtherapee-cli "\$@"
EOF
cat >"$TOOLS/bin/magick" <<EOF
#!/usr/bin/env bash
exec "$TOOLS/im7/magick" "\$@"
EOF
for b in dcraw_emu dcraw_half half_mt unprocessed_raw raw-identify; do
	cat >"$TOOLS/bin/$b" <<EOF
#!/usr/bin/env bash
export LD_LIBRARY_PATH="$LIBRAW_DIR/lib\${LD_LIBRARY_PATH:+:\$LD_LIBRARY_PATH}"
exec "$LIBRAW_DIR/bin/$b" "\$@"
EOF
done
cat >"$TOOLS/bin/vips-edit" <<EOF
#!/usr/bin/env bash
export PYTHONPATH="$TOOLS/pyvips\${PYTHONPATH:+:\$PYTHONPATH}"
exec python3 -I -c 'import sys; sys.path.insert(0, "$TOOLS/pyvips"); sys.argv = sys.argv[1:]; exec(open(sys.argv[0]).read())' "$BENCH/lib/vips_edit.py" "\$@"
EOF
cat >"$TOOLS/bin/rawpy-dev" <<EOF
#!/usr/bin/env bash
exec "$RAWPY_ENV/bin/python" -I "$BENCH/lib/rawpy_dev.py" "\$@"
EOF
chmod +x "$TOOLS/bin/"*

# --- verify + record versions ----------------------------------------------
export PATH=$TOOLS/bin:$PATH
V=$TOOLS/versions.tsv
: >"$V"
rec() { printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"$V"; log "$1: $2 ($3)"; }

dtv=$(darktable-cli --version 2>/dev/null | grep -m1 '^darktable ' | awk '{print $2}' || true)
[[ -n $dtv ]] && rec darktable "$dtv" "AppImage $DT_VERSION extracted" || rec darktable MISSING "run bench/setup.sh"
rtv=$(rawtherapee-cli -v 2>/dev/null | grep -m1 -i 'version' | sed 's/.*[Vv]ersion[: ]*//;s/,.*//' || true)
[[ -n $rtv ]] && rec rawtherapee "$rtv" "AppImage $RT_VERSION extracted" || rec rawtherapee MISSING "run bench/setup.sh"
imv=$(magick -version 2>/dev/null | head -1 | sed 's/^Version: ImageMagick //;s/ https.*//' || true)
[[ -n $imv ]] && rec imagemagick7 "$imv" "portable static build" || rec imagemagick7 MISSING ""
im6=$(convert -version 2>/dev/null | head -1 | sed 's/^Version: ImageMagick //;s/ https.*//' || true)
[[ -n $im6 ]] && rec imagemagick6 "$im6" "Debian apt" || true
vv=$(vips --version 2>/dev/null || true)
[[ -n $vv ]] && rec libvips "$vv" "Debian apt libvips-tools" || rec libvips MISSING ""
pv=$(cat "$TOOLS/pyvips/VERSION" 2>/dev/null || true)
[[ -n $pv ]] && rec pyvips "$pv" "ABI mode over apt libvips" || rec pyvips MISSING ""
lrv=$(strings "$LIBRAW_DIR/lib/libraw_r.so"* 2>/dev/null | grep -m1 -E '^0\.[0-9]+\.[0-9]+' || true)
[[ -z $lrv ]] && lrv=$(ls "$LIBRAW_DIR/lib" 2>/dev/null | sed -n 's/libraw_r\.so\.\([0-9.]*\)$/\1/p' | head -1)
[[ -x $LIBRAW_DIR/bin/dcraw_emu ]] && rec libraw "${lrv:-0.22.3}" "$LIBRAW_DIR" || rec libraw MISSING "$LIBRAW_DIR"
rpv=$("$RAWPY_ENV/bin/python" -I -c 'import rawpy, PIL; print(rawpy.__version__, "(LibRaw", ".".join(map(str, rawpy.libraw_version)) + ", Pillow", PIL.__version__ + ")")' 2>/dev/null || true)
[[ -n $rpv ]] && rec rawpy "$rpv" "PyPI wheels in a virtual environment" || rec rawpy MISSING "run bench/setup.sh"
rec hyperfine "$(hyperfine --version | awk '{print $2}')" apt
rec parallel "$(parallel --version 2>/dev/null | head -1 | awk '{print $3}')" apt
log "versions written to $V"
