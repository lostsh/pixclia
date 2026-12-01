/*
 * librawdump: test-only helper that uses LibRaw as a black box to dump the
 * unprocessed sensor data and the metadata package develop needs, so it
 * can be tested on real raw files independently of rawroom's own decoders.
 * It only calls LibRaw's public API (no LibRaw code is copied) and is never
 * built into rawroom. Copyright (c) 2026 rawroom authors, MIT licence.
 *
 * Build:
 *   gcc -O2 -o librawdump librawdump.c -I$LIBRAW/include \
 *       -L$LIBRAW/lib -lraw -lm
 * Run:
 *   LD_LIBRARY_PATH=$LIBRAW/lib ./librawdump in.CR2 out.rawdump
 *
 * Output: text header lines "key values...", a line "END", then the data as
 * little-endian uint16 (W*H*Channels values, row-major, no padding).
 */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <libraw/libraw.h>

/* colour of raw pixel (x, y), anchored at the raw origin (LibRaw's
 * COLOR() is relative to the visible area). */
static int colour(libraw_data_t *lr, int x, int y)
{
	int r = ((y - lr->sizes.top_margin) % 48 + 48) % 48;
	int c = ((x - lr->sizes.left_margin) % 48 + 48) % 48;
	int v = libraw_COLOR(lr, r, c);
	return v == 3 ? 1 : v;
}

int main(int argc, char **argv)
{
	if (argc != 3) {
		fprintf(stderr, "usage: librawdump in.raw out.rawdump\n");
		return 2;
	}
	libraw_data_t *lr = libraw_init(0);
	int ret = libraw_open_file(lr, argv[1]);
	if (ret == LIBRAW_SUCCESS)
		ret = libraw_unpack(lr);
	if (ret != LIBRAW_SUCCESS) {
		fprintf(stderr, "%s: %s\n", argv[1], libraw_strerror(ret));
		return 1;
	}
	libraw_rawdata_t *rd = &lr->rawdata;
	libraw_image_sizes_t *sz = &lr->sizes;
	libraw_colordata_t *co = &lr->color;
	int W = sz->raw_width, H = sz->raw_height, ch = 1;
	if (!rd->raw_image) {
		if (!rd->color3_image && !rd->color4_image) {
			fprintf(stderr, "%s: no raw data\n", argv[1]);
			return 1;
		}
		ch = 3;
	}
	FILE *f = fopen(argv[2], "wb");
	if (!f) {
		perror(argv[2]);
		return 1;
	}
	fprintf(f, "size %d %d %d\n", W, H, ch);
	fprintf(f, "crop %d %d %d %d\n", sz->left_margin, sz->top_margin,
		sz->left_margin + sz->width, sz->top_margin + sz->height);
	int period = lr->idata.filters == 9 ? 6 : 2;
	if (ch == 1) {
		fprintf(f, "cfa %d", period);
		for (int y = 0; y < period; y++)
			for (int x = 0; x < period; x++)
				fprintf(f, " %d", colour(lr, x, y));
		fprintf(f, "\n");
	}
	/* black per CFA position (or per channel for linear data) */
	fprintf(f, "black");
	int nb = ch == 1 ? period * period : 3;
	for (int i = 0; i < nb; i++) {
		int x = ch == 1 ? i % period : 0, y = ch == 1 ? i / period : 0;
		int col = ch == 1 ? libraw_COLOR(lr, ((y - sz->top_margin) % 48 + 48) % 48,
						 ((x - sz->left_margin) % 48 + 48) % 48)
				  : i;
		unsigned b = co->black + co->cblack[col & 3];
		if (co->cblack[4] && co->cblack[5])
			b += co->cblack[6 + (y % co->cblack[4]) * co->cblack[5] + x % co->cblack[5]];
		fprintf(f, " %u", b);
	}
	fprintf(f, "\n");
	fprintf(f, "white %u\n", co->maximum);
	fprintf(f, "cam_mul %g %g %g %g\n", co->cam_mul[0], co->cam_mul[1], co->cam_mul[2], co->cam_mul[3]);
	fprintf(f, "pre_mul %g %g %g %g\n", co->pre_mul[0], co->pre_mul[1], co->pre_mul[2], co->pre_mul[3]);
	fprintf(f, "cam_xyz");
	for (int i = 0; i < 3; i++)
		for (int j = 0; j < 3; j++)
			fprintf(f, " %g", co->cam_xyz[i][j]);
	fprintf(f, "\n");
	fprintf(f, "baseline_exposure %g\n", co->dng_levels.baseline_exposure);
	fprintf(f, "flip %d\n", sz->flip);
	fprintf(f, "make %s\n", lr->idata.make);
	fprintf(f, "model %s\n", lr->idata.model);
	fprintf(f, "END\n");
	unsigned short *row = malloc((size_t)W * ch * 2);
	for (int y = 0; y < H; y++) {
		if (ch == 1) {
			memcpy(row, (char *)rd->raw_image + (size_t)y * sz->raw_pitch, (size_t)W * 2);
		} else if (rd->color3_image) {
			memcpy(row, (char *)rd->color3_image + (size_t)y * sz->raw_pitch, (size_t)W * 6);
		} else {
			unsigned short(*p)[4] = (void *)((char *)rd->color4_image + (size_t)y * sz->raw_pitch);
			for (int x = 0; x < W; x++)
				for (int c = 0; c < 3; c++)
					row[x * 3 + c] = p[x][c];
		}
		fwrite(row, 2, (size_t)W * ch, f);
	}
	free(row);
	fclose(f);
	libraw_close(lr);
	return 0;
}
