/* Play raw 16 kHz mono s16le on Vector MultiMedia2.
 * tinyplay ignores -n, so its ring stays 128ms and sentence gaps underrun.
 * period 1024 x 8 is 512ms and still consumes at realtime (measured on device).
 * x10/x16 fail pcm_open on Vector MM2 — do not raise period_count.
 * Gap underruns are held from Go with a one-period silence prime (see
 * alsa_player.go), not by enlarging this ring.
 * The Q6 DSP crackles for the whole utterance if a write is shorter than one
 * period, so bytes are held until 2048 (1024 frames) are ready.
 * start_threshold is one period: the first word starts on that first write.
 *
 * When a Bluetooth speaker is connected, /tmp/wire-bt-route is 1 and this
 * player sends the same PCM to ankibluetoothd instead of the internal speaker.
 */
#include <errno.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/time.h>
#include <sys/un.h>
#include <time.h>
#include <unistd.h>
#include <tinyalsa/pcm.h>

static const char* kRoutePath = "/tmp/wire-bt-route";
static const char* kPcmPath = "/tmp/wire-bt-pcm.sock";
static const uint32_t kPcmMagic = 0x4d435057;

static int RouteOn(void) {
	int fd = open(kRoutePath, O_RDONLY);
	if (fd < 0)
		return 0;
	char buf[4] = {0};
	ssize_t n = read(fd, buf, sizeof(buf) - 1);
	close(fd);
	return n > 0 && buf[0] == '1';
}

static int WriteAll(int fd, const void* buf, size_t len) {
	const unsigned char* in = (const unsigned char*)buf;
	size_t sent = 0;
	while (sent < len) {
		ssize_t n = send(fd, in + sent, len - sent, MSG_NOSIGNAL);
		if (n < 0 && errno == EINTR)
			continue;
		if (n <= 0)
			return -1;
		sent += (size_t)n;
	}
	return 0;
}

static int OpenBluetooth(void) {
	int fd = socket(AF_UNIX, SOCK_STREAM, 0);
	if (fd < 0)
		return -1;
	struct sockaddr_un addr;
	memset(&addr, 0, sizeof(addr));
	addr.sun_family = AF_UNIX;
	strncpy(addr.sun_path, kPcmPath, sizeof(addr.sun_path) - 1);
	struct timeval timeout = {1, 0};
	setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &timeout, sizeof(timeout));
	if (connect(fd, (struct sockaddr*)&addr, sizeof(addr)) < 0) {
		int stalled = errno == EAGAIN || errno == EWOULDBLOCK;
		close(fd);
		return stalled ? -2 : -1;
	}
	int sndbuf = 8192;
	setsockopt(fd, SOL_SOCKET, SO_SNDBUF, &sndbuf, sizeof(sndbuf));
	uint32_t magic = kPcmMagic;
	uint32_t rate = 16000;
	uint16_t channels = 1;
	uint16_t bits = 16;
	if (WriteAll(fd, &magic, 4) != 0 ||
	    WriteAll(fd, &rate, 4) != 0 ||
	    WriteAll(fd, &channels, 2) != 0 ||
	    WriteAll(fd, &bits, 2) != 0) {
		close(fd);
		return -2;
	}
	return fd;
}

static void Pace(const struct timespec* start, unsigned long frames, unsigned int rate) {
	unsigned long long elapsed_ns;
	unsigned long long due_ns;
	struct timespec now;
	clock_gettime(CLOCK_MONOTONIC, &now);
	elapsed_ns = (unsigned long long)(now.tv_sec - start->tv_sec) * 1000000000ull;
	if (now.tv_nsec >= start->tv_nsec)
		elapsed_ns += (unsigned long long)(now.tv_nsec - start->tv_nsec);
	else
		elapsed_ns -= (unsigned long long)(start->tv_nsec - now.tv_nsec);
	due_ns = frames * 1000000000ull / rate;
	if (due_ns > elapsed_ns) {
		struct timespec wait;
		unsigned long long left = due_ns - elapsed_ns;
		wait.tv_sec = (time_t)(left / 1000000000ull);
		wait.tv_nsec = (long)(left % 1000000000ull);
		nanosleep(&wait, NULL);
	}
}

/* Sends one period. If the bridge stalls, the rest of this clip is consumed
 * silently so speech neither hangs nor leaks onto the internal speaker. */
static void SendBluetooth(int* out, const unsigned char* buf, size_t len,
                          struct timespec* start, unsigned long* frames) {
	if (*out >= 0 && WriteAll(*out, buf, len) != 0) {
		close(*out);
		*out = -1;
		clock_gettime(CLOCK_MONOTONIC, start);
		*frames = 0;
	}
	*frames += 1024;
	Pace(start, *frames, 16000);
}

static int PlayBluetooth(int in_fd) {
	int out = OpenBluetooth();
	if (out == -1)
		return -1;
	unsigned char buf[2048];
	unsigned int fill = 0;
	unsigned long frames = 0;
	struct timespec start;
	clock_gettime(CLOCK_MONOTONIC, &start);
	for (;;) {
		if (!RouteOn()) {
			if (out >= 0)
				close(out);
			return -1;
		}
		ssize_t n = read(in_fd, buf + fill, sizeof(buf) - fill);
		if (n < 0) {
			if (errno == EINTR)
				continue;
			if (out >= 0)
				close(out);
			return -1;
		}
		if (n == 0) {
			if (fill) {
				memset(buf + fill, 0, sizeof(buf) - fill);
				SendBluetooth(&out, buf, sizeof(buf), &start, &frames);
			}
			break;
		}
		fill += (unsigned int)n;
		if (fill < sizeof(buf))
			continue;
		SendBluetooth(&out, buf, sizeof(buf), &start, &frames);
		fill = 0;
	}
	/* Mixer keeps about 80ms queued after the last write. */
	if (out >= 0) {
		usleep(120000);
		close(out);
	}
	return 0;
}

static int PlayAlsa(int in_fd) {
	struct pcm_config cfg;
	memset(&cfg, 0, sizeof(cfg));
	cfg.channels = 1;
	cfg.rate = 16000;
	cfg.period_size = 1024;
	cfg.period_count = 8;
	cfg.format = PCM_FORMAT_S16_LE;
	cfg.start_threshold = 1024; /* one period, 64ms */
	struct pcm *pcm = pcm_open(0, 1, PCM_OUT, &cfg);
	if (!pcm || !pcm_is_ready(pcm)) {
		fprintf(stderr, "pcm_open: %s\n", pcm ? pcm_get_error(pcm) : "null");
		if (pcm)
			pcm_close(pcm);
		return 1;
	}
	unsigned char buf[2048];
	unsigned int fill = 0;
	for (;;) {
		ssize_t n = read(in_fd, buf + fill, sizeof(buf) - fill);
		if (n < 0) {
			if (errno == EINTR)
				continue;
			perror("read");
			pcm_close(pcm);
			return 1;
		}
		if (n == 0) {
			if (fill) {
				memset(buf + fill, 0, sizeof(buf) - fill);
				if (pcm_write(pcm, buf, sizeof(buf)) != 0) {
					fprintf(stderr, "pcm_write: %s\n", pcm_get_error(pcm));
					pcm_close(pcm);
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
			return 1;
		}
		fill = 0;
	}
	pcm_close(pcm);
	return 0;
}

int main(int argc, char **argv) {
	if (argc < 2) {
		fprintf(stderr, "usage: xiaozhi-play <raw-s16le>\n");
		return 2;
	}
	FILE *in = fopen(argv[1], "rb");
	if (!in) {
		perror(argv[1]);
		return 1;
	}
	int fd = fileno(in);
	int rc = 1;
	if (RouteOn() && PlayBluetooth(fd) == 0) {
		rc = 0;
	} else {
		/* FIFO input cannot be rewound. If Bluetooth fails after some
		 * bytes were read, ALSA continues with whatever is still unread. */
		rc = PlayAlsa(fd);
	}
	fclose(in);
	return rc;
}
