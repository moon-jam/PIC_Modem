/* ITU-T V.22 calling modem, 1200 bit/s. See v22.h.
 *
 * Rates: the ISR runs at FS = 19531.25 Hz (TMR2 postscaler, same as V.21).
 * TX makes one PWM sample per interrupt. RX gets one ADC sample every second
 * interrupt, FR = 9765.625 Hz.
 *
 * TX: 1200 Hz carrier, 600 baud. Each symbol is a point at 45 + 90*ph degrees.
 * Between symbol instants I and Q cross-fade with a raised-cosine shape, so the
 * output is exactly on the point at each symbol instant and has no jumps.
 *
 * RX: multiply by exp(-j*pi*n/2), a 2441.4 Hz local carrier that costs only sign
 * flips, then an 8-sample moving sum on I and Q. That sum has nulls at
 * multiples of 1220.7 Hz: our own 1200 Hz echo lands at -1241 Hz and the mixing
 * image near FR/2, both close to a null. The 2400 Hz signal ends up at -41.4 Hz,
 * a fixed -24.8 degrees per symbol that the frequency correction (afc) removes.
 * The ISR takes I/Q at each symbol instant and half a symbol earlier; main does
 * the rest: differential detection, Gardner timing, descrambling, handshake. */
#include "v22.h"
#include "sine.h"

#define TX_STEP 4027u               /* 1200 Hz: 65536 * 1200 / FS (1200.1 Hz) */
#define TX_BAUD 131941395UL         /* 600 baud: 2^32 * 600 / FS */
#define RX_BAUD 263882791UL         /* 600 baud: 2^32 * 600 / FR */
#define K       90                  /* I/Q amplitude; |I + jQ| = 127, like V.21 */

/* Handshake timing. now counts 300 Hz ticks, the symbol counters are 600 Hz. */
#define USB1_SYMS   93              /* 155 ms of unscrambled binary 1 from the answerer */
#define GAP_TICKS   137             /* then we stay silent 456 ms */
#define SB1_BITS    324             /* 270 ms of scrambled binary 1 back */
#define WAIT_TICKS  230             /* then 765 ms more before CONNECT */
#define TRAIN_TICKS 1500            /* give up training after 5 s */

/* Carrier detect on en = 16 x average(|I| + |Q|) at symbol instants. */
#define CD_ON   1000
#define CD_OFF  500

#define AFC_INIT (18 << 8)          /* +25.3 deg, angle units of 1/256 turn x 256 */
#define AFC_STEP 16                 /* per symbol, 1/16 of an angle unit */
#define TED_FAST 16                 /* Gardner step, 1/4096 symbol units, while training */
#define TED_SLOW 4                  /* and in data mode */

#define ABS(x) ((x) < 0 ? -(x) : (x))

volatile uint8_t v22_tx, v22_rx, v22_cd;

/* ---- ISR side ---------------------------------------------------------- */

#define DQ 16                       /* phase steps queued by main for the ISR */
static uint8_t dq[DQ];
static volatile uint8_t dq_in, dq_out;
static uint32_t tx_acc;
static uint16_t tx_car;
static uint8_t tx_ph, tx_prev;

static const int8_t pa[4] = { K, -K, -K, K };
static const int8_t pb[4] = { K, K, -K, -K };
/* K * cos(pi * i / 32): from the old point (i = 0) to the new one (i -> 32) */
static const int8_t xfade[32] = {
    90, 90, 88, 86, 83, 79, 75, 70, 64, 57, 50, 42, 34, 26, 18, 9,
    0, -9, -18, -26, -34, -42, -50, -57, -64, -70, -75, -79, -83, -86, -88, -90
};

/* signed 8 x 8 on the PIC's unsigned hardware multiplier, then fix the signs */
static int16_t smul(int8_t a, int8_t b)
{
    uint16_t p = (uint16_t)((uint8_t)a * (uint8_t)b);

    if (a < 0)
        p -= (uint16_t)(uint8_t)b << 8;
    if (b < 0)
        p -= (uint16_t)(uint8_t)a << 8;
    return (int16_t)p;
}

/* The accumulators step by less than 2^31, so a wrap shows in the top byte alone. */
#define TOP(x) ((uint8_t)((x) >> 24))

uint8_t v22_isr_tx(void)
{
    uint8_t top = TOP(tx_acc), i;
    int8_t a, b, c, s;

    tx_acc += TX_BAUD;
    if (TOP(tx_acc) < top) {        /* symbol instant: we are on tx_ph now */
        tx_prev = tx_ph;
        if (dq_out != dq_in) {
            tx_ph = (uint8_t)((tx_ph + dq[dq_out]) & 3);
            dq_out = (uint8_t)((dq_out + 1) & (DQ - 1));
        }
    }
    i = (uint8_t)(TOP(tx_acc) >> 3);
    a = pa[tx_ph];
    b = pb[tx_ph];
    if (a != pa[tx_prev])
        a = pa[tx_prev] > 0 ? xfade[i] : (int8_t)-xfade[i];
    if (b != pb[tx_prev])
        b = pb[tx_prev] > 0 ? xfade[i] : (int8_t)-xfade[i];
    tx_car += TX_STEP;
    c = (int8_t)(sine[(uint8_t)((uint8_t)(tx_car >> 8) + 64)] - 128);
    s = (int8_t)(sine[(uint8_t)(tx_car >> 8)] - 128);
    return (uint8_t)(128 + ((smul(a, c) - smul(b, s)) >> 7));
}

#define SQ 16                       /* symbols handed from the ISR to main: 27 ms, more than a say() */
static int16_t sq_i[SQ], sq_q[SQ], sq_mi[SQ], sq_mq[SQ];
static volatile uint8_t sq_in, sq_out;
static int16_t ring[8], sum_i, sum_q, mid_i, mid_q;
static uint8_t rx_n;
static uint32_t rx_acc;
static volatile int8_t rx_adj;      /* main: timing nudge, 1/4096 symbol units */

void v22_isr_rx(int16_t x)
{
    uint8_t k = rx_n++ & 7;
    int16_t v = (k + 1) & 2 ? -x : x;   /* x * exp(-j*pi*k/2): +I, -Q, -I, +Q */
    int16_t old = ring[k];
    uint8_t top = TOP(rx_acc);

    ring[k] = v;
    if (k & 1)
        sum_q += v - old;
    else
        sum_i += v - old;

    rx_acc += RX_BAUD;
    if (rx_adj) {                   /* adj << 20: add adj * 16 to the top 16 bits */
        ((uint16_t *)&rx_acc)[1] += (uint16_t)(rx_adj * 16);
        rx_adj = 0;
    }
    if (!(top & 0x80) && (TOP(rx_acc) & 0x80)) {
        mid_i = sum_i;              /* half a symbol before the next instant */
        mid_q = sum_q;
    } else if (TOP(rx_acc) < top) { /* symbol instant */
        uint8_t n = (uint8_t)((sq_in + 1) & (SQ - 1));
        if (n != sq_out) {
            sq_i[sq_in] = sum_i;
            sq_q[sq_in] = sum_q;
            sq_mi[sq_in] = mid_i;
            sq_mq[sq_in] = mid_q;
            sq_in = n;
        }
    }
}

/* ---- main side --------------------------------------------------------- */

#define TQ 32                       /* bytes to send */
#define RQ 64                       /* bytes received */
static uint8_t tq[TQ], rq[RQ];
static uint8_t tq_in, tq_out, rq_in, rq_out;

static uint8_t state, txc, rxc, rsr, scr_ones, dscr_ones, usb_cnt;
static uint16_t t0, en, afc, ones_cnt, tsr;
static uint32_t scr, dscr;
static int8_t prev_i, prev_q;

/* dibit (first bit << 1 | second) <-> phase step in quarter turns, V.22 table:
 * 00 +90, 01 0, 10 +180, 11 +270. The table is its own inverse. */
static const uint8_t dibit_step[4] = { 1, 0, 2, 3 };

static uint8_t scramble(uint8_t in)    /* 1 + x^-14 + x^-17 */
{
    uint8_t out;

    if (scr_ones == 64)             /* 64 ones out: invert the next input */
        in ^= 1, scr_ones = 0;
    out = in ^ (uint8_t)(scr >> 13 & 1) ^ (uint8_t)(scr >> 16 & 1);
    scr = scr << 1 | out;
    scr_ones = out ? scr_ones + 1 : 0;
    return out;
}

static uint8_t descramble(uint8_t in)
{
    uint8_t out = in ^ (uint8_t)(dscr >> 13 & 1) ^ (uint8_t)(dscr >> 16 & 1);

    if (dscr_ones == 64)
        out ^= 1, dscr_ones = 0;
    dscr = dscr << 1 | in;
    dscr_ones = in ? dscr_ones + 1 : 0;
    return out;
}

static uint8_t tx_bit(void)         /* async 8N1, marks between characters */
{
    uint8_t b;

    if (!txc) {
        if (state != V22_DATA || tq_out == tq_in)
            return 1;
        tsr = (uint16_t)tq[tq_out] << 1 | 0x200;
        tq_out = (uint8_t)((tq_out + 1) & (TQ - 1));
        txc = 10;
    }
    txc--;
    b = (uint8_t)(tsr & 1);
    tsr >>= 1;
    return b;
}

static void rx_bit(uint8_t b)
{
    if (b)
        ones_cnt += ones_cnt != 0xFFFF;
    else
        ones_cnt = 0;
    if (state != V22_DATA)
        return;
    if (!rxc) {
        if (!b)
            rxc = 9, rsr = 0;       /* start bit */
    } else if (--rxc) {
        rsr >>= 1;
        if (b)
            rsr |= 0x80;
    } else if (b) {                 /* stop bit ok */
        uint8_t n = (uint8_t)((rq_in + 1) & (RQ - 1));
        if (n != rq_out) {
            rq[rq_in] = rsr;
            rq_in = n;
        }
    }
}

static uint8_t agc;                 /* I/Q right shift that keeps them within int8 */

static int8_t to8(int16_t v)
{
    v >>= agc;
    return v > 127 ? 127 : v < -127 ? -127 : (int8_t)v;
}

/* All the products below are int8 x int8, one hardware multiply on the PIC. */
static void symbol(int16_t i16, int16_t q16, int16_t mi16, int16_t mq16)
{
    int8_t i, q, mi, mq, di, dq2, cs, sn;
    int16_t ri, rq2, e1, e2;
    uint8_t q4, dib, a;

    en += (uint16_t)(ABS(i16) + ABS(q16)) - (en >> 4);
    if (en > CD_ON)
        v22_cd = 1;
    else if (en < CD_OFF)
        v22_cd = 0;
    /* en / 16 is about 1.3 x amplitude; aim for an amplitude of 45..90 */
    for (agc = 0; agc < 6 && (en >> agc) > 1800; agc++)
        ;
    i = to8(i16);
    q = to8(q16);
    mi = to8(mi16);
    mq = to8(mq16);

    /* Gardner timing error: transition times the half-way sample */
    e1 = (int16_t)(int8_t)((i - prev_i) / 2) * mi;
    e2 = (int16_t)(int8_t)((q - prev_q) / 2) * mq;
    if (v22_cd)
        rx_adj = (int8_t)((int32_t)e1 + e2 > 0 ? 1 : -1) * (state == V22_DATA ? TED_SLOW : TED_FAST);

    /* phase change since the last symbol, rotated by the frequency correction */
    di = (int8_t)(((int16_t)i * prev_i + (int16_t)q * prev_q) >> 8);
    dq2 = (int8_t)(((int16_t)q * prev_i - (int16_t)i * prev_q) >> 8);
    prev_i = i;
    prev_q = q;
    a = (uint8_t)(afc >> 8);
    cs = (int8_t)(sine[(uint8_t)(a + 64)] - 128);
    sn = (int8_t)(sine[a] - 128);
    ri = (int16_t)di * cs - (int16_t)dq2 * sn;
    rq2 = (int16_t)di * sn + (int16_t)dq2 * cs;

    if (ABS(ri) >= ABS(rq2))
        q4 = ri >= 0 ? 0 : 2, e1 = q4 ? -rq2 : rq2;
    else
        q4 = rq2 >= 0 ? 1 : 3, e1 = q4 == 1 ? -ri : ri;
    if (v22_cd)                     /* residual angle > 0: turn the correction back */
        afc += e1 > 0 ? (uint16_t)-AFC_STEP : AFC_STEP;

    dib = dibit_step[q4];
    if (dib == 3 && v22_cd)
        usb_cnt += usb_cnt != 255;
    else
        usb_cnt = 0;
    rx_bit(descramble(dib >> 1));
    rx_bit(descramble(dib & 1));
    if (usb_cnt >= 8)               /* unscrambled ones: not the answer to our SB1 */
        ones_cnt = 0;
}

void v22_start(uint16_t now)
{
    v22_tx = v22_rx = 0;
    v22_cd = 0;
    dq_in = dq_out = sq_in = sq_out = 0;
    tq_in = tq_out = rq_in = rq_out = 0;
    sum_i = sum_q = 0;
    for (rx_n = 0; rx_n < 8; rx_n++)
        ring[rx_n] = 0;
    rx_n = 0;
    rx_adj = 0;
    en = 0;
    afc = AFC_INIT;
    usb_cnt = txc = rxc = scr_ones = dscr_ones = 0;
    ones_cnt = 0;
    state = V22_LISTEN;
    t0 = now;
    v22_rx = 1;
}

void v22_stop(void)
{
    v22_tx = v22_rx = 0;
    v22_cd = 0;
    state = V22_OFF;
}

uint8_t v22_poll(uint16_t now)
{
    while (sq_out != sq_in) {
        symbol(sq_i[sq_out], sq_q[sq_out], sq_mi[sq_out], sq_mq[sq_out]);
        sq_out = (uint8_t)((sq_out + 1) & (SQ - 1));
    }

    switch (state) {
    case V22_LISTEN:
        if (usb_cnt >= USB1_SYMS)
            state = V22_GAP, t0 = now;
        break;
    case V22_GAP:
        if ((uint16_t)(now - t0) >= GAP_TICKS)
            state = V22_TRAIN, t0 = now, ones_cnt = 0;
        break;
    case V22_TRAIN:
        if (ones_cnt >= SB1_BITS)
            state = V22_WAIT, t0 = now;
        else if ((uint16_t)(now - t0) >= TRAIN_TICKS)
            state = V22_LOST;
        break;
    case V22_WAIT:
        if ((uint16_t)(now - t0) >= WAIT_TICKS)
            state = V22_DATA, rxc = 0;
        break;
    case V22_DATA:
        if (!v22_cd)
            state = V22_LOST;
        break;
    }

    if (state >= V22_TRAIN && state <= V22_DATA) {
        uint8_t n;
        while ((n = (uint8_t)((dq_in + 1) & (DQ - 1))) != dq_out) {
            uint8_t b1 = scramble(tx_bit());
            dq[dq_in] = dibit_step[b1 << 1 | scramble(tx_bit())];
            dq_in = n;
        }
        v22_tx = 1;
    } else
        v22_tx = 0;
    return state;
}

uint8_t v22_put(uint8_t c)
{
    uint8_t n = (uint8_t)((tq_in + 1) & (TQ - 1));

    if (n == tq_out)
        return 0;
    tq[tq_in] = c;
    tq_in = n;
    return 1;
}

int16_t v22_get(void)
{
    uint8_t c;

    if (rq_out == rq_in)
        return -1;
    c = rq[rq_out];
    rq_out = (uint8_t)((rq_out + 1) & (RQ - 1));
    return c;
}

void v22_flush(void)
{
    rq_out = rq_in;
}
