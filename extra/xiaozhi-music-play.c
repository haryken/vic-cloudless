/* Play raw mono s16le on Vector MultiMedia2 at the song sample rate.
 * Do not use /usr/bin/tinyplay for music: that path was overwritten with
 * xiaozhi-play, which always opens 16 kHz. 44.1 kHz PCM then plays ~2.76x
 * slow and pitched down.
 * Period must stay 1024: with period 2048 the DSP consumes ~3-4x faster
 * than real time (sped-up, distorted music).
 * Writes stay period-aligned; a short write crackles on the Q6 DSP.
 */
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <tinyalsa/pcm.h>

int main(int argc, char **argv) {
	if (argc < 3) {
		fprintf(stderr, "usage: xiaozhi-music-play <raw-s16le> <rate>\n");
		return 2;
	}
	int rate = atoi(argv[2]);
	if (rate != 44100 && rate != 48000) {
		fprintf(stderr, "xiaozhi-music-play: unsupported rate %d\n", rate);
		return 2;
	}
	FILE *in = fopen(argv[1], "rb");
	if (!in) {
		perror(argv[1]);
		return 1;
	}
	struct pcm_config cfg;
	memset(&cfg, 0, sizeof(cfg));
	cfg.channels = 1;
	cfg.rate = (unsigned int)rate;
	cfg.period_size = 1024;
	cfg.period_count = 8;
	cfg.format = PCM_FORMAT_S16_LE;
	cfg.start_threshold = 1024;
	struct pcm *pcm = pcm_open(0, 1, PCM_OUT, &cfg);
	if (!pcm || !pcm_is_ready(pcm)) {
		fprintf(stderr, "pcm_open: %s\n", pcm ? pcm_get_error(pcm) : "null");
		if (pcm)
			pcm_close(pcm);
		fclose(in);
		return 1;
	}
	int fd = fileno(in);
	unsigned char buf[2048];
	unsigned int fill = 0;
	for (;;) {
		ssize_t n = read(fd, buf + fill, sizeof(buf) - fill);
		if (n < 0) {
			if (errno == EINTR)
				continue;
			perror("read");
			pcm_close(pcm);
			fclose(in);
			return 1;
		}
		if (n == 0) {
			if (fill) {
				memset(buf + fill, 0, sizeof(buf) - fill);
				if (pcm_write(pcm, buf, sizeof(buf)) != 0) {
					fprintf(stderr, "pcm_write: %s\n", pcm_get_error(pcm));
					pcm_close(pcm);
					fclose(in);
					return 1;
				}
			}
			break;
		}
		fill += (unsigned int)n;
		if (fill < sizeof(buf))
			continue;
		if (pcm_write(pcm, buf, sizeof(buf)) != 0) {
			fprintf(stderr, "pcm_write: %s\n", pcm_get_error(pcm));
			pcm_close(pcm);
			fclose(in);
			return 1;
		}
		fill = 0;
	}
	pcm_close(pcm);
	fclose(in);
	return 0;
}
