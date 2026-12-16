/* V.22 bench on a PC: runs src/v22.c (the PIC code) against a floating-point
 * V.22 answering modem through a model of the board's analog path.
 *
 *   cc -O2 -o v22sim tools/v22sim.c -lm      (or MSVC: cl /O2 tools\v22sim.c)
 *   ./v22sim [--old-filter] [--df Hz] [--ppm n] [--noise mV] [--echo r] [--amp V] [--secs s]
 *
 * Answerer model (written from V.22 itself, not from v22.c): silence, 2100 Hz
 * answer tone, 75 ms silence, unscrambled binary 1 at 2400 Hz until it has
 * heard 270 ms of scrambled binary 1 from us, scrambled binary 1 for 765 ms,
 * then data. Root-raised-cosine shaping, 75% roll-off. Its receiver for our
 * 1200 Hz signal uses its own Gardner timing and differential detection.
 *
 * Analog model: PIC PWM duty -> R6/C6 + Sallen-Key low-pass (TX_OUT) -> line.
 * HYB_OUT = answerer signal + echo * TX_OUT + noise -> two MFB band-pass
 * stages (U3) -> RX_FILT -> 10-bit ADC (0..5 V, 2.5 V = 512) every 2nd sample. */
#define _USE_MATH_DEFINES
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "../src/v22.c"

#define FS 19531.25
#define BETA 0.75

static double frand(void) { return (rand() + 0.5) / (RAND_MAX + 1.0); }
static double gauss(void) { return sqrt(-2 * log(frand())) * cos(2 * M_PI * frand()); }

/* ---- biquads (bilinear, prewarped) ---- */
typedef struct { double b0, b1, b2, a1, a2, z1, z2; } biquad;
static double bq_run(biquad *f, double x)
{
    double y = f->b0 * x + f->z1;
    f->z1 = f->b1 * x - f->a1 * y + f->z2;
    f->z2 = f->b2 * x - f->a2 * y;
    return y;
}
/* analog H(s) = (n2 s^2 + n1 s + n0) / (s^2 + d1 s + d0), prewarped at fw */
static biquad bq_make(double n2, double n1, double n0, double d1, double d0, double fw)
{
    double w = 2 * M_PI * fw, k = w / tan(w / (2 * FS)), k2 = k * k;
    double a0 = k2 + d1 * k + d0;
    biquad f = { (n2 * k2 + n1 * k + n0) / a0, (2 * n0 - 2 * n2 * k2) / a0, (n2 * k2 - n1 * k + n0) / a0,
                 (2 * d0 - 2 * k2) / a0, (k2 - d1 * k + d0) / a0, 0, 0 };
    return f;
}
/* multiple-feedback band-pass, equal C: R1 in, R3 to ground (VREF), R2 feedback */
static biquad mfb(double r1, double r2, double r3, double c)
{
    double d1 = 2 / (r2 * c), d0 = (r1 + r3) / (r1 * r2 * r3 * c * c);
    return bq_make(0, -1 / (r1 * c), 0, d1, d0, sqrt(d0) / (2 * M_PI));
}

/* ---- V.22 bits, from the Recommendation ---- */
typedef struct { unsigned sr; int ones; } scr_t;
static int scr_bit(scr_t *s, int in)   /* scrambler, 1 + x^-14 + x^-17 */
{
    int out;
    if (s->ones == 64) { in = !in; s->ones = 0; }
    out = in ^ ((s->sr >> 13) & 1) ^ ((s->sr >> 16) & 1);
    s->sr = (s->sr << 1 | out) & 0x1FFFF;
    s->ones = out ? s->ones + 1 : 0;
    return out;
}
static int dscr_bit(scr_t *s, int in)
{
    int out = in ^ ((s->sr >> 13) & 1) ^ ((s->sr >> 16) & 1);
    if (s->ones == 64) { out = !out; s->ones = 0; }
    s->sr = (s->sr << 1 | in) & 0x1FFFF;
    s->ones = in ? s->ones + 1 : 0;
    return out;
}
/* phase change in degrees for dibit "b1 b2" (V.22 table 1) */
static int dibit_deg(int b1, int b2) { return b1 ? (b2 ? 270 : 180) : (b2 ? 0 : 90); }

typedef struct { const char *s; int pos, cnt; unsigned sr; } async_tx;
static int async_bit(async_tx *a, int data_ok)
{
    int b;
    if (!a->cnt) {
        if (!data_ok || !a->s[a->pos]) return 1;
        a->sr = (unsigned)(unsigned char)a->s[a->pos++] << 1 | 0x200;
        a->cnt = 10;
    }
    b = a->sr & 1; a->sr >>= 1; a->cnt--;
    return b;
}
typedef struct { int cnt; unsigned sr; char buf[4096]; int n; } async_rx;
static void async_rx_bit(async_rx *a, int b)
{
    if (!a->cnt) { if (!b) { a->cnt = 9; a->sr = 0; } }
    else if (--a->cnt) { a->sr = a->sr >> 1 | (b ? 0x80 : 0); }
    else if (b && a->n < (int)sizeof a->buf - 1) a->buf[a->n++] = (char)a->sr;
}

static double rrc(double t)            /* t in symbols */
{
    double b = BETA, x = 4 * b * t;
    if (fabs(t) < 1e-9) return 1 - b + 4 * b / M_PI;
    if (fabs(fabs(x) - 1) < 1e-9)
        return b / sqrt(2) * ((1 + 2 / M_PI) * sin(M_PI / (4 * b)) + (1 - 2 / M_PI) * cos(M_PI / (4 * b)));
    return (sin(M_PI * t * (1 - b)) + x * cos(M_PI * t * (1 + b))) / (M_PI * t * (1 - x * x));
}

enum { A_SIL1, A_ANS, A_SIL2, A_USB1, A_SB1, A_DATA };
static const char *aname[] = { "silence", "2100 Hz ANS", "silence", "USB1", "SB1", "DATA" };
static const char *pname[] = { "OFF", "LISTEN", "GAP", "TRAIN", "WAIT", "DATA", "LOST" };

#define MAXSYM 20000

int main(int argc, char **argv)
{
    int old_filter = 0, i;
    double df = 0.7, ppm = 30, noise_mv = 5, echo = 0.2, secs = 12, amp = 0.7;
    const char *msg_a = "The quick brown fox jumps over the lazy dog 0123456789\r\n"
                        "PACK MY BOX WITH FIVE DOZEN LIQUOR JUGS !@#$%^&*()\r\n";
    const char *msg_p = "Hello from the PIC at 1200 bit/s, sphinx of black quartz judge my vow\r\n";

    for (i = 1; i < argc; i++) {
        if (!strcmp(argv[i], "--old-filter")) old_filter = 1;
        else if (!strcmp(argv[i], "--df") && i + 1 < argc) df = atof(argv[++i]);
        else if (!strcmp(argv[i], "--ppm") && i + 1 < argc) ppm = atof(argv[++i]);
        else if (!strcmp(argv[i], "--noise") && i + 1 < argc) noise_mv = atof(argv[++i]);
        else if (!strcmp(argv[i], "--echo") && i + 1 < argc) echo = atof(argv[++i]);
        else if (!strcmp(argv[i], "--secs") && i + 1 < argc) secs = atof(argv[++i]);
        else if (!strcmp(argv[i], "--amp") && i + 1 < argc) amp = atof(argv[++i]);
        else { fprintf(stderr, "unknown option %s\n", argv[i]); return 2; }
    }
    srand(1);

    /* analog path */
    biquad tx1 = bq_make(0, 0, 0, 0, 0, 1000);  /* placeholder, replaced below */
    {   /* R6/C6 first order at 3386 Hz as a biquad with no s^2 term */
        double w = 1 / (4.7e3 * 10e-9);
        double k = 2 * FS, a0 = k + w;
        biquad f = { w / a0, w / a0, 0, (w - k) / a0, 0, 0, 0 };
        tx1 = f;
    }
    double sk_w = 1 / (10e3 * sqrt(6.8e-9 * 3.3e-9)), sk_q = sqrt(6.8e-9 * 3.3e-9) / (2 * 3.3e-9);
    biquad tx2 = bq_make(0, 0, sk_w * sk_w, sk_w / sk_q, sk_w * sk_w, sk_w / (2 * M_PI));
    biquad bp1, bp2;
    if (old_filter) { bp1 = mfb(27e3, 56e3, 1.5e3, 10e-9); bp2 = mfb(27e3, 56e3, 1.5e3, 10e-9); }
    else            { bp1 = mfb(10e3, 22e3, 5.6e3, 10e-9); bp2 = mfb(10e3, 22e3, 5.6e3, 10e-9); }

    /* answerer transmitter */
    static double sym_ph[MAXSYM];
    int nsym = 0, astate = A_SIL1, apstate = -1;
    double fa = 2400 + df, ta = 1 / (600 * (1 + ppm * 1e-6)), t_usb = 0, t_state = 0, ph = 45;
    double a_amp = amp;                 /* peak at HYB_OUT; the V.21 tone measured ~0.7 V */
    scr_t a_scr = { 0x1ABCD, 0 }, a_dscr = { 0, 0 };
    async_tx a_out = { msg_a, 0, 0, 0 };
    async_rx a_in = { 0 };

    /* answerer receiver for our 1200 Hz */
    double bi[16] = { 0 }, bq2[16] = { 0 }, si = 0, sq = 0;
    double ts = 0, tsym = FS / 600.0, zi = 0, zq = 0, zpi = 0, zpq = 0, mi = 0, mq = 0;
    double afc_a = 0;
    int sb1_bits = 0, raw11 = 0, a_connect = 0;
    double t_a_connect = -1, t_p_connect = -1;

    /* PIC side */
    async_tx p_out = { msg_p, 0, 0, 0 };
    char p_buf[4096]; int p_n = 0;
    int pstate_prev = -1, p_sent = 0;
    unsigned long n, nmax = (unsigned long)(secs * FS);
    double tx_v = 0;
    long sym_count = 0, adj_sum = 0;

    v22_start(0);
    for (n = 0; n < nmax; n++) {
        double t = n / FS, a_sig = 0, line, hyb, rxf, duty;
        uint16_t now = (uint16_t)(n * 300 / FS);

        /* ---- answerer state and signal ---- */
        switch (astate) {
        case A_SIL1: if (t >= 0.30) astate = A_ANS, t_state = t; break;
        case A_ANS:  if (t - t_state >= 1.00) astate = A_SIL2, t_state = t; break;
        case A_SIL2: if (t - t_state >= 0.075) astate = A_USB1, t_state = t, t_usb = t; break;
        case A_SB1:  if (t - t_state >= 0.765) astate = A_DATA, t_state = t, a_connect = 1, t_a_connect = t; break;
        }
        if (astate != apstate) { printf("%7.3f s  answerer: %s\n", t, aname[astate]); apstate = astate; }
        if (astate == A_ANS)
            a_sig = a_amp * sin(2 * M_PI * 2100 * t);
        else if (astate >= A_USB1) {
            double u = (t - t_usb) / ta;    /* time in symbols since USB1 started */
            int k0 = (int)floor(u) - 4, k;
            while (nsym <= (int)floor(u) + 5 && nsym < MAXSYM) {
                int b1, b2;
                if (astate == A_USB1) b1 = b2 = 1;
                else { int d = astate == A_DATA && t - t_state >= 1.0;   /* someone types a bit later */
                       b1 = scr_bit(&a_scr, async_bit(&a_out, d)); b2 = scr_bit(&a_scr, async_bit(&a_out, d)); }
                if (astate == A_USB1) { scr_bit(&a_scr, 1); scr_bit(&a_scr, 1); }
                ph = fmod(ph + dibit_deg(b1, b2), 360);
                sym_ph[nsym++] = ph;
            }
            double re = 0, im = 0;
            for (k = k0 < 0 ? 0 : k0; k <= (int)floor(u) + 4 && k < nsym; k++) {
                double p = rrc(u - k);
                re += p * cos(sym_ph[k] * M_PI / 180);
                im += p * sin(sym_ph[k] * M_PI / 180);
            }
            double w = 2 * M_PI * fa * t;
            a_sig = a_amp * 0.75 * (re * cos(w) - im * sin(w));
        }

        /* ---- PIC: ISR then main ---- */
        duty = v22_tx ? v22_isr_tx() : 128;
        tx_v = bq_run(&tx2, bq_run(&tx1, (duty - 128) / 128.0 * 1.0));   /* TX_OUT, ~1 V peak */
        line = a_sig;                                   /* answerer as seen at the hybrid */
        hyb = line + echo * tx_v + noise_mv * 1e-3 * gauss();
        rxf = bq_run(&bp2, bq_run(&bp1, hyb));
        if (!(n & 1) && v22_rx) {
            int adc = (int)lround(rxf * 1024 / 5) + 512;
            if (adc < 0) adc = 0;
            if (adc > 1023) adc = 1023;
            int8_t before = rx_adj;
            v22_isr_rx((int16_t)(adc - 512));
            if (before) adj_sum += before;
        }
        {
            uint8_t st = v22_poll(now);
            int16_t c;
            if (st != pstate_prev) {
                printf("%7.3f s  PIC: %s\n", t, pname[st]);
                pstate_prev = st;
                if (st == V22_DATA) t_p_connect = t;
                if (st == V22_LOST) break;
            }
            if (st == V22_DATA && msg_p[p_sent] && v22_put((uint8_t)msg_p[p_sent])) p_sent++;
            while ((c = v22_get()) >= 0 && p_n < (int)sizeof p_buf - 1) p_buf[p_n++] = (char)c;
        }

        /* ---- answerer receiver: our signal on the line ---- */
        {
            double x = tx_v + 0.002 * gauss(), w = 2 * M_PI * 1200 * t;
            int j = n & 15;
            si += x * cos(w) - bi[j]; bi[j] = x * cos(w);
            sq += -x * sin(w) - bq2[j]; bq2[j] = -x * sin(w);
            if (n >= ts - tsym / 2 && n < ts - tsym / 2 + 1) { mi = si; mq = sq; }
            if (n >= ts) {
                double di, dq, ang, e;
                int q4, b1, b2;
                zi = si; zq = sq;
                e = (zi - zpi) * mi + (zq - zpq) * mq;
                e /= (zi * zi + zq * zq + 1e-9);
                ts += tsym - 2.0 * e;
                di = zi * zpi + zq * zpq; dq = zq * zpi - zi * zpq;
                ang = atan2(dq, di) * 180 / M_PI - afc_a;
                while (ang < -45) ang += 360;
                while (ang >= 315) ang -= 360;
                q4 = (int)floor((ang + 45) / 90);
                afc_a += 0.02 * (ang - q4 * 90);
                b1 = (q4 == 2 || q4 == 3); b2 = (q4 == 0 || q4 == 3);    /* 0:01 90:00 180:10 270:11 */
                raw11 = (b1 && b2) ? raw11 + 1 : 0;
                b1 = dscr_bit(&a_dscr, b1); b2 = dscr_bit(&a_dscr, b2);
                if (zi * zi + zq * zq > 1e-4) {
                    sb1_bits = (b1 && b2 && raw11 < 8) ? sb1_bits + 2 : 0;
                    if (astate == A_USB1 && sb1_bits >= 324) astate = A_SB1, t_state = t;
                    if (a_connect) { async_rx_bit(&a_in, b1); async_rx_bit(&a_in, b2); }
                } else
                    sb1_bits = 0;
                zpi = zi; zpq = zq;
                sym_count++;
            }
        }
    }

    a_in.buf[a_in.n] = 0;
    p_buf[p_n] = 0;
    printf("\nfilter %s, df %+.1f Hz, %+.0f ppm, noise %.1f mV, echo %.2f\n",
           old_filter ? "old (1.78 kHz, Q 3.1)" : "new (1.79 kHz, Q 1.24)", df, ppm, noise_mv, echo);
    printf("PIC connect at %.3f s, answerer connect at %.3f s\n", t_p_connect, t_a_connect);
    printf("PIC afc %.1f deg, timing nudges %ld\n", (afc >> 8) * 360.0 / 256, adj_sum);
    {
        int sent = a_out.pos, ok = 0;
        for (i = 0; i < p_n && i < sent; i++) ok += p_buf[i] == msg_a[i];
        printf("answerer -> PIC: sent %d, got %d, %d match  [%s]\n", sent, p_n, ok, p_buf);
        sent = p_sent; ok = 0;
        for (i = 0; i < a_in.n && i < sent; i++) ok += a_in.buf[i] == msg_p[i];
        printf("PIC -> answerer: sent %d, got %d, %d match  [%s]\n", sent, a_in.n, ok, a_in.buf);
        return !(t_p_connect > 0 && t_a_connect > 0 && p_n == a_out.pos && ok == sent && sent > 0);
    }
}
