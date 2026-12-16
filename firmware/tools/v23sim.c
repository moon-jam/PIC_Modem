/* V.23 receive bench on a PC: can the PIC board receive V.23 mode 2 (1200 bit/s, mark
 * 1300 Hz, space 2100 Hz) through its analog path and comparator, with the CCP2 capture
 * kind of demodulator the V.21 code uses?
 *
 *   cc -O2 -o v23sim tools/v23sim.c -lm      (or MSVC: cl /O2 tools\v23sim.c)
 *   ./v23sim [--filter old|v22|v23] [--noise mV] [--amp V] [--echo r] [--df Hz] [--ppm n]
 *            [--chars n] [--hyst mV] [--sweep]
 *
 * Sender (the commercial modem): phase-continuous FSK, async 8N1 random characters with
 * random idle gaps. Our own 75 bit/s back channel (390/450 Hz) goes out through the board's
 * TX filter and leaks back through the hybrid (--echo).
 *
 * Analog model at 1 MHz: HYB_OUT = line + echo * TX_OUT + noise -> two MFB band-pass stages
 * (U3) -> LM393 with hysteresis (R21 10k / R22 470k: about +/-52 mV) -> edge times rounded to
 * TMR1 ticks (10 MHz).
 *
 * PIC demodulator (what the firmware would do, integer only): CCP2 captures every edge
 * (the ISR flips rising/falling). Edges closer than 150 us to the last kept one are chatter
 * and dropped. At each kept edge, the last two half periods together are one full period:
 * longer than a 1700 Hz period is mark, shorter is space (using full periods cancels the
 * comparator's uneven duty). A software UART samples that level in the 19531.25 Hz ISR. */
#define _USE_MATH_DEFINES
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define FA 1000000.0                    /* analog simulation rate */
#define FCY 10000000.0                  /* TMR1 */
#define FISR 19531.25                   /* the PIC's sample interrupt */
#define BAUD 1200.0

static double frand(void) { return (rand() + 0.5) / (RAND_MAX + 1.0); }
static double gauss(void) { return sqrt(-2 * log(frand())) * cos(2 * M_PI * frand()); }

typedef struct { double b0, b1, b2, a1, a2, z1, z2; } biquad;
static double bq_run(biquad *f, double x)
{
    double y = f->b0 * x + f->z1;
    f->z1 = f->b1 * x - f->a1 * y + f->z2;
    f->z2 = f->b2 * x - f->a2 * y;
    return y;
}
static biquad bq_make(double n2, double n1, double n0, double d1, double d0, double fw)
{
    double w = 2 * M_PI * fw, k = w / tan(w / (2 * FA)), k2 = k * k;
    double a0 = k2 + d1 * k + d0;
    biquad f = { (n2 * k2 + n1 * k + n0) / a0, (2 * n0 - 2 * n2 * k2) / a0, (n2 * k2 - n1 * k + n0) / a0,
                 (2 * d0 - 2 * k2) / a0, (k2 - d1 * k + d0) / a0, 0, 0 };
    return f;
}
static biquad mfb(double r1, double r2, double r3, double c)
{
    double d1 = 2 / (r2 * c), d0 = (r1 + r3) / (r1 * r2 * r3 * c * c);
    return bq_make(0, -1 / (r1 * c), 0, d1, d0, sqrt(d0) / (2 * M_PI));
}

typedef struct {
    const char *filter;
    double noise_mv, amp, echo, df, ppm, hyst_mv;
    int chars;
} config;

/* one run: returns characters wrong or missing */
static int run(const config *c, int verbose)
{
    double r1 = 27e3, r2 = 56e3, r3 = 1.5e3;
    if (!strcmp(c->filter, "v22")) { r1 = 10e3; r2 = 22e3; r3 = 3.3e3; }
    if (!strcmp(c->filter, "v23")) { r1 = 10e3; r2 = 22e3; r3 = 7.5e3; }
    biquad bp1 = mfb(r1, r2, r3, 10e-9), bp2 = mfb(r1, r2, r3, 10e-9);
    /* TX path for the echo: R6/C6 then Sallen-Key (as in v22sim) */
    double sk_w = 1 / (10e3 * sqrt(6.8e-9 * 3.3e-9)), sk_q = sqrt(6.8e-9 * 3.3e-9) / (2 * 3.3e-9);
    biquad tx2 = bq_make(0, 0, sk_w * sk_w, sk_w / sk_q, sk_w * sk_w, sk_w / (2 * M_PI));
    double rc_w = 1 / (4.7e3 * 10e-9), tx1 = 0;

    /* the characters to send: 8N1, each followed by 0..3 idle bits */
    int n = c->chars, i;
    unsigned char *sent = malloc(n);
    int nbits = 40 + n * 13, nb = 0;
    unsigned char *bits = malloc(nbits);
    for (i = 0; i < 40; i++) bits[nb++] = 1;                    /* carrier first */
    for (i = 0; i < n; i++) {
        int b, gap = rand() % 4;
        sent[i] = (unsigned char)(32 + rand() % 95);
        bits[nb++] = 0;
        for (b = 0; b < 8; b++) bits[nb++] = sent[i] >> b & 1;
        bits[nb++] = 1;
        while (gap--) bits[nb++] = 1;
    }
    for (i = 0; i < 20; i++) bits[nb++] = 1;

    double tbit = 1 / (BAUD * (1 + c->ppm * 1e-6)), total = nb * tbit;
    double ph = 0, ph75 = 0, t;
    long steps = (long)(total * FA), s;
    int cmp = 0;                         /* comparator output */
    double prev_x = 0, hyst = c->hyst_mv * 1e-3;

    /* PIC side */
    long last_edge = -1, half_prev = 0;
    int level = 1;                       /* demodulated: 1 mark */
    double next_isr = 0;
    /* UART */
    int ustate = -1, ubits = 0, ucount = 0; unsigned uacc = 0;
    unsigned char *got = malloc(n + 100); int ngot = 0;
    unsigned phase = 0;                  /* 16-bit bit-time accumulator, as the firmware does */
    const unsigned inc = (unsigned)(65536.0 * BAUD / FISR + 0.5);

    for (s = 0; s < steps; s++) {
        t = s / FA;
        int bi = (int)(t / tbit);
        double f = (bits[bi < nb ? bi : nb - 1] ? 1300 : 2100) + c->df;
        ph += 2 * M_PI * f / FA;
        double line = c->amp * sin(ph);
        /* our back channel: 75 bit/s alternating pattern on 390/450 Hz, ~1 V at TX_OUT */
        double f75 = ((int)(t * 75) & 1) ? 390 : 450;
        ph75 += 2 * M_PI * f75 / FA;
        double pwm = sin(ph75);
        tx1 += (pwm - tx1) * rc_w / FA;
        double txo = bq_run(&tx2, tx1);
        /* noise_mv is the noise in a 4 kHz telephone band (white noise, scaled for the 1 MHz model) */
        double x = bq_run(&bp2, bq_run(&bp1, line + c->echo * txo + c->noise_mv * 1e-3 * sqrt(FA / 2 / 4000) * gauss()));
        /* comparator with hysteresis; an edge's time is where x crossed the switching level */
        int newcmp = cmp;
        if (!cmp && x > hyst) newcmp = 1;
        else if (cmp && x < -hyst) newcmp = 0;
        if (newcmp != cmp) {
            double lvl = newcmp ? hyst : -hyst, frac = (lvl - prev_x) / (x - prev_x);
            long tick = (long)((s - 1 + frac) / FA * FCY);         /* TMR1 capture */
            cmp = newcmp;
            if (last_edge < 0) last_edge = tick;
            else {
                long half = tick - last_edge;
                if (half >= (long)(FCY * 150e-6)) {                 /* else chatter: drop */
                    long full = half + half_prev;
                    if (half_prev > 0 && full < (long)(FCY / 900))  /* in band */
                        level = full > (long)(FCY / 1700) ? 1 : 0;
                    half_prev = half;
                    last_edge = tick;
                }
            }
        }
        prev_x = x;

        /* the PIC's sample interrupt: software UART on the demodulated level */
        if (t >= next_isr) {
            next_isr += 1 / FISR;
            if (ustate < 0) {                                       /* idle: wait for a start bit */
                if (level == 0) { ustate = 0; phase = 32768 - inc; ubits = 0; uacc = 0; ucount = 0; }
            } else {
                unsigned np = (phase + inc) & 0xFFFF;
                int tick_bit = np < phase;                          /* wrapped: middle of a bit */
                phase = np;
                if (tick_bit) {
                    if (ucount == 0) {                              /* middle of the start bit */
                        if (level != 0) ustate = -1;                /* a glitch, not a start */
                    } else if (ucount <= 8) uacc |= (unsigned)level << (ucount - 1);
                    else {
                        if (level == 1 && ngot < n + 100) got[ngot++] = (unsigned char)uacc;
                        ustate = -1;
                    }
                    ucount++;
                }
            }
        }
    }

    /* compare: in order, counting what is missing or different */
    int bad = 0, j = 0;
    for (i = 0; i < n; i++) {
        if (j < ngot && got[j] == sent[i]) { j++; continue; }
        bad++;
        if (j + 1 < ngot && got[j + 1] == sent[i]) j += 2;          /* an extra byte crept in */
        else if (j < ngot && i + 1 < n && got[j] == sent[i + 1]) {} /* this one was lost */
        else j++;
    }
    if (verbose)
        printf("filter %-3s noise %5.1f mV amp %.2f V echo %.2f df %+4.0f Hz %+5.0f ppm hyst %3.0f mV: "
               "%d/%d characters wrong (%d received)\n",
               c->filter, c->noise_mv, c->amp, c->echo, c->df, c->ppm, c->hyst_mv, bad, n, ngot);
    free(sent); free(bits); free(got);
    return bad;
}

int main(int argc, char **argv)
{
    config c = { "old", 5, 0.7, 0.2, 0, 0, 52, 1000 };
    int sweep = 0, i;
    for (i = 1; i < argc; i++) {
        if (!strcmp(argv[i], "--filter") && i + 1 < argc) c.filter = argv[++i];
        else if (!strcmp(argv[i], "--noise") && i + 1 < argc) c.noise_mv = atof(argv[++i]);
        else if (!strcmp(argv[i], "--amp") && i + 1 < argc) c.amp = atof(argv[++i]);
        else if (!strcmp(argv[i], "--echo") && i + 1 < argc) c.echo = atof(argv[++i]);
        else if (!strcmp(argv[i], "--df") && i + 1 < argc) c.df = atof(argv[++i]);
        else if (!strcmp(argv[i], "--ppm") && i + 1 < argc) c.ppm = atof(argv[++i]);
        else if (!strcmp(argv[i], "--hyst") && i + 1 < argc) c.hyst_mv = atof(argv[++i]);
        else if (!strcmp(argv[i], "--chars") && i + 1 < argc) c.chars = atoi(argv[++i]);
        else if (!strcmp(argv[i], "--sweep")) sweep = 1;
        else { fprintf(stderr, "unknown option %s\n", argv[i]); return 2; }
    }
    srand(1);
    if (!sweep) return run(&c, 1) ? 1 : 0;

    const char *filters[] = { "old", "v22", "v23" };
    double noises[] = { 5, 50, 100, 150, 200 };   /* in a 4 kHz band; signal 0.7 V peak = 0.5 V rms */
    for (int f = 0; f < 3; f++) {
        config k = c;
        k.filter = filters[f];
        for (int z = 0; z < 5; z++) { k.noise_mv = noises[z]; srand(1); run(&k, 1); }
        k.noise_mv = 5;
        k.amp = 0.15; srand(1); run(&k, 1); k.amp = 0.7;
        k.df = 15; srand(1); run(&k, 1); k.df = -15; srand(1); run(&k, 1); k.df = 0;
        k.ppm = 500; srand(1); run(&k, 1); k.ppm = 0;
        k.echo = 1.0; srand(1); run(&k, 1); k.echo = 0.2;
    }
    return 0;
}
