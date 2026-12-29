/* Record the Bluetooth headset microphone and write raw 16 kHz mono s16le to
 * stdout. ankibluetoothd has already opened the SCO link at the given rate.
 * MultiMedia5 is used because MultiMedia1 and 2 carry playback.
 */
#include <errno.h>
#include <signal.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <tinyalsa/mixer.h>
#include <tinyalsa/pcm.h>

#define kDevice 12

static volatile sig_atomic_t sStop = 0;

static void OnSignal(int sig) {
	(void)sig;
	sStop = 1;
}

static int WriteOut(const void* buf, size_t len) {
	const unsigned char* in = (const unsigned char*)buf;
	size_t sent = 0;
	while (sent < len) {
		ssize_t n = write(STDOUT_FILENO, in + sent, len - sent);
		if (n < 0 && errno == EINTR)
			continue;
		if (n <= 0)
			return -1;
		sent += (size_t)n;
	}
	return 0;
}

int main(int argc, char** argv) {
	int rate = argc > 1 ? atoi(argv[1]) : 0;
	if (rate != 8000 && rate != 16000) {
		fprintf(stderr, "usage: bt-mic-cap 8000|16000\n");
		return 2;
	}
	struct sigaction sa;
	memset(&sa, 0, sizeof(sa));
	sa.sa_handler = OnSignal;
	sigaction(SIGTERM, &sa, NULL);
	sigaction(SIGINT, &sa, NULL);
	signal(SIGPIPE, SIG_IGN);

	struct mixer* mixer = mixer_open(0);
	if (!mixer) {
		fprintf(stderr, "mixer_open failed\n");
		return 1;
	}
	struct mixer_ctl* route = mixer_get_ctl_by_name(mixer, "MultiMedia5 Mixer INTERNAL_BT_SCO_TX");
	struct mixer_ctl* speed = mixer_get_ctl_by_name(mixer, "Internal BTSCO SampleRate");
	if (!route || !speed) {
		fprintf(stderr, "Bluetooth SCO mixer controls missing\n");
		mixer_close(mixer);
		return 1;
	}
	mixer_ctl_set_enum_by_string(speed, rate == 16000 ? "BTSCO_RATE_16KHZ" : "BTSCO_RATE_8KHZ");
	mixer_ctl_set_value(route, 0, 1);

	unsigned int period = (unsigned int)rate / 50; /* 20 ms */
	struct pcm_config cfg;
	memset(&cfg, 0, sizeof(cfg));
	cfg.channels = 1;
	cfg.rate = (unsigned int)rate;
	cfg.period_size = period;
	cfg.period_count = 8;
	cfg.format = PCM_FORMAT_S16_LE;
	struct pcm* pcm = pcm_open(0, kDevice, PCM_IN, &cfg);
	int rc = 0;
	if (!pcm || !pcm_is_ready(pcm)) {
		fprintf(stderr, "pcm_open: %s\n", pcm ? pcm_get_error(pcm) : "null");
		rc = 1;
	} else {
		int16_t in[320];
		int16_t out[640];
		int16_t last = 0;
		while (!sStop) {
			int got = pcm_readi(pcm, in, period);
			if (got < 0) {
				if (sStop)
					break;
				fprintf(stderr, "pcm_readi: %s\n", pcm_get_error(pcm));
				rc = 1;
				break;
			}
			if (rate == 16000) {
				if (WriteOut(in, (size_t)got * 2) != 0)
					break;
				continue;
			}
			for (int i = 0; i < got; i++) {
				out[i * 2] = (int16_t)(((int32_t)last + in[i]) / 2);
				out[i * 2 + 1] = in[i];
				last = in[i];
			}
			if (WriteOut(out, (size_t)got * 4) != 0)
				break;
		}
	}
	if (pcm)
		pcm_close(pcm);
	mixer_ctl_set_value(route, 0, 0);
	mixer_close(mixer);
	return rc;
}
