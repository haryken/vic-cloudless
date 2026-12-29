/* Bluetooth-aware wrapper installed over /usr/bin/tinyplay.
 * Music and the tinyplay fallback pass a raw PCM file plus -r/-c.
 * When /tmp/wire-bt-route is 1, send that PCM to ankibluetoothd.
 * Otherwise exec the stock player saved as /usr/bin/tinyplay.stock.
 * Bluetooth skips the codec RX gain, so music is scaled here by master_volume.
 */
#include <errno.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/time.h>
#include <sys/un.h>
#include <time.h>
#include <unistd.h>

static const char* kRoutePath = "/tmp/wire-bt-route";
static const char* kPcmPath = "/tmp/wire-bt-pcm.sock";
static const char* kStock = "/usr/bin/tinyplay.stock";
static const char* kSettingsPath =
	"/data/data/com.anki.victor/persistent/jdocs/vic.RobotSettings.json";
static const char* kMusicFifo = "xiaozhi_music.fifo";
static const uint32_t kPcmMagic = 0x4d435057;

#define kUnityGain 32768
/* Q15 gain for master_volume 0..5, same curve as the other MM2 PCM players:
 * mute, -22 dB, -17 dB, -11 dB, -6 dB, 0 dB. */
static const int kMusicGain[6] = {0, 2603, 4629, 9235, 16423, kUnityGain};

/* Returns master_volume 0..5, or -1 when the settings file cannot be read. */
static int ReadMasterVolume(void) {
	int fd = open(kSettingsPath, O_RDONLY);
	if (fd < 0)
		return -1;
	char buf[8192];
	size_t len = 0;
	while (len < sizeof(buf) - 1) {
		ssize_t n = read(fd, buf + len, sizeof(buf) - 1 - len);
		if (n < 0 && errno == EINTR)
			continue;
		if (n <= 0)
			break;
		len += (size_t)n;
	}
	close(fd);
	buf[len] = '\0';
	const char* key = strstr(buf, "\"master_volume\"");
	if (!key)
		return -1;
	const char* colon = strchr(key, ':');
	if (!colon)
		return -1;
	char* end = NULL;
	long vol = strtol(colon + 1, &end, 10);
	if (end == colon + 1 || vol < 0 || vol > 5)
		return -1;
	return (int)vol;
}

/* Scales whole frames in place and ramps from *gain to target over the chunk. */
static void ScaleMusic(unsigned char* buf, size_t frames, unsigned int channels,
                       int* gain, int target) {
	int from = *gain;
	if (frames == 0 || (from == kUnityGain && target == kUnityGain)) {
		*gain = target;
		return;
	}
	for (size_t i = 0; i < frames; i++) {
		int g = target;
		if (from != target)
			g = from + (int)((long long)(target - from) * (long long)(i + 1) / (long long)frames);
		for (unsigned int c = 0; c < channels; c++) {
			unsigned char* p = buf + (i * channels + c) * 2;
			int16_t s = (int16_t)(uint16_t)(p[0] | (p[1] << 8));
			int16_t out = (int16_t)(((int32_t)s * g) / kUnityGain);
			p[0] = (unsigned char)(out & 0xff);
			p[1] = (unsigned char)(((uint16_t)out >> 8) & 0xff);
		}
	}
	*gain = target;
}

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

static void Pace(const struct timespec* start, unsigned long frames, unsigned int rate) {
	struct timespec now;
	unsigned long long elapsed_ns;
	unsigned long long due_ns;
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

static int PlayBluetooth(const char* path, unsigned int rate, unsigned int channels) {
	FILE* in = fopen(path, "rb");
	if (!in)
		return -2;
	int out = socket(AF_UNIX, SOCK_STREAM, 0);
	if (out < 0) {
		fclose(in);
		return -2;
	}
	struct sockaddr_un addr;
	memset(&addr, 0, sizeof(addr));
	addr.sun_family = AF_UNIX;
	strncpy(addr.sun_path, kPcmPath, sizeof(addr.sun_path) - 1);
	/* Give up instead of hanging the song if the bridge stops reading. */
	struct timeval timeout = {3, 0};
	setsockopt(out, SOL_SOCKET, SO_SNDTIMEO, &timeout, sizeof(timeout));
	if (connect(out, (struct sockaddr*)&addr, sizeof(addr)) < 0) {
		int stalled = errno == EAGAIN || errno == EWOULDBLOCK;
		close(out);
		fclose(in);
		return stalled ? -1 : -2;
	}
	int sndbuf = 8192;
	setsockopt(out, SOL_SOCKET, SO_SNDBUF, &sndbuf, sizeof(sndbuf));
	uint32_t magic = kPcmMagic;
	uint32_t rate32 = rate;
	uint16_t channels16 = (uint16_t)channels;
	uint16_t bits = 16;
	if (WriteAll(out, &magic, 4) != 0 ||
	    WriteAll(out, &rate32, 4) != 0 ||
	    WriteAll(out, &channels16, 2) != 0 ||
	    WriteAll(out, &bits, 2) != 0) {
		close(out);
		fclose(in);
		return -1;
	}
	unsigned char buf[2048];
	unsigned long frames = 0;
	unsigned int frame_bytes = channels * 2;
	int music = strstr(path, kMusicFifo) != NULL;
	int gain = kUnityGain;
	int target = kUnityGain;
	unsigned long next_poll = 0;
	size_t carry = 0;
	if (music) {
		int vol = ReadMasterVolume();
		gain = target = kMusicGain[vol < 0 ? 3 : vol];
		next_poll = rate / 5;
	}
	struct timespec start;
	clock_gettime(CLOCK_MONOTONIC, &start);
	for (;;) {
		if (!RouteOn()) {
			close(out);
			fclose(in);
			return -1;
		}
		size_t got = fread(buf + carry, 1, sizeof(buf) - carry, in);
		if (got == 0)
			break;
		size_t n = carry + got;
		carry = 0;
		if (music) {
			if (frames >= next_poll) {
				int vol = ReadMasterVolume();
				if (vol >= 0)
					target = kMusicGain[vol];
				next_poll = frames + rate / 5;
			}
			size_t whole = n - n % frame_bytes;
			ScaleMusic(buf, whole / frame_bytes, channels, &gain, target);
			carry = n - whole;
			n = whole;
			if (n == 0)
				continue;
		}
		if (WriteAll(out, buf, n) != 0) {
			close(out);
			fclose(in);
			return -1;
		}
		if (carry > 0)
			memmove(buf, buf + n, carry);
		frames += n / frame_bytes;
		Pace(&start, frames, rate);
	}
	usleep(120000);
	close(out);
	fclose(in);
	return 0;
}

int main(int argc, char** argv) {
	const char* path = NULL;
	unsigned int rate = 44100;
	unsigned int channels = 2;
	int raw = 0;
	for (int i = 1; i < argc; i++) {
		if (strcmp(argv[i], "-r") == 0 && i + 1 < argc) {
			rate = (unsigned int)atoi(argv[++i]);
		} else if (strcmp(argv[i], "-c") == 0 && i + 1 < argc) {
			channels = (unsigned int)atoi(argv[++i]);
		} else if (strcmp(argv[i], "-i") == 0 && i + 1 < argc) {
			raw = strcmp(argv[++i], "raw") == 0;
		} else if (argv[i][0] != '-' && path == NULL) {
			path = argv[i];
		}
	}
	if (RouteOn() && raw && path && rate >= 8000 && rate <= 48000 &&
	    (channels == 1 || channels == 2)) {
		int bt = PlayBluetooth(path, rate, channels);
		if (bt == 0)
			return 0;
		/* A FIFO cannot be replayed after a partial Bluetooth read. */
		if (bt == -1)
			return 1;
	}
	execv(kStock, argv);
	perror(kStock);
	return 1;
}
