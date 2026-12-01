/*
 * librawmosaic: test-only helper that uses LibRaw as a black box to dump
 * the unpacked mosaic (raw_image) of a raw file, so that the decoders of
 * package raw can be compared with it value for value. It only calls
 * LibRaw's public API and is never built into rawroom.
 * Copyright (c) 2026 rawroom authors, MIT licence.
 *
 * Build:
 *   cc -O2 -o librawmosaic librawmosaic.c -I$LIBRAW/include -L$LIBRAW/lib -lraw -lm
 * Run:
 *   LD_LIBRARY_PATH=$LIBRAW/lib ./librawmosaic in.raw out.mosaic
 *
 * Output: "W H\n" then W*H little-endian uint16 values, row-major. When
 * LibRaw fails, nothing is written and the exit status is 3; other errors
 * exit with 1 or 2.
 */
#include <stdio.h>
#include <stdlib.h>
#include <libraw/libraw.h>

int main(int argc, char **argv)
{
	if (argc != 3) {
		fprintf(stderr, "usage: librawmosaic in.raw out.mosaic\n");
		return 2;
	}
	libraw_data_t *lr = libraw_init(0);
	int ret = libraw_open_file(lr, argv[1]);
	if (ret == LIBRAW_SUCCESS)
		ret = libraw_unpack(lr);
	if (ret != LIBRAW_SUCCESS) {
		fprintf(stderr, "%s: %s\n", argv[1], libraw_strerror(ret));
		return 3;
	}
	if (!lr->rawdata.raw_image) {
		fprintf(stderr, "%s: no single-channel raw image\n", argv[1]);
		return 3;
	}
	int W = lr->sizes.raw_width, H = lr->sizes.raw_height;
	int pitch = lr->sizes.raw_pitch / 2;
	FILE *f = fopen(argv[2], "wb");
	if (!f) {
		perror(argv[2]);
		return 1;
	}
	fprintf(f, "%d %d\n", W, H);
	unsigned char *row = malloc(2 * (size_t)W);
	for (int y = 0; y < H; y++) {
		const unsigned short *p = lr->rawdata.raw_image + (size_t)y * pitch;
		for (int x = 0; x < W; x++) {
			row[2 * x] = p[x] & 0xff;
			row[2 * x + 1] = p[x] >> 8;
		}
		fwrite(row, 2, W, f);
	}
	free(row);
	if (fclose(f) != 0) {
		perror(argv[2]);
		return 1;
	}
	libraw_close(lr);
	return 0;
}
