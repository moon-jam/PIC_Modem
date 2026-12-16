/* Copy of src/modem.c for test/rxdiag.c, plus an RX period histogram.
 * Every RX_CMP rising-edge period lands in one rx_hist bucket (by frequency):
 *   0 <700 Hz   1 700..1300 (our own 980/1180 echo)   2 1300..1500
 *   3 1500..1750 (1650 mark)   4 1750..2000 (1850 space)   5 2000..2400
 *   6 >2400: chatter, dropped by the filter (period measured from the last kept edge)
 * Buckets 3 and 4 are exactly the band the carrier detector accepts. */
#include <xc.h>
#include "../src/modem.h"
#include "../src/sine.h"

volatile uint16_t rx_hist[7];

/* TMR2 runs the CCP1 PWM at 10 MHz / 64 = 156.25 kHz (PR2 = 63, 8-bit duty).
 * Its 1:8 postscaler interrupts at FS, the DDS sample rate. */
#define FCY     10000000UL
#define FS      19531.25
#define STEP(f) ((uint16_t)((f) * 65536.0 / FS + 0.5))
#define MARK    STEP(980)
#define SPACE   STEP(1180)

/* TMR1 counts at FCY, so a capture-to-capture difference is one RX_CMP period. */
#define PERIOD(f) ((uint16_t)(FCY / (f)))
#define CD_ON   255     /* valid periods before carrier on, about 150 ms */
#define CD_OFF  6       /* bit times without a valid period before carrier off */

#define QSIZE   64      /* power of two */
#define NEXT(i) (((i) + 1) & (QSIZE - 1))

volatile uint8_t ticks, carrier, tx_on;

/* Each index has one writer: *_in by the producer, *_out by the consumer. */
static uint8_t txq[QSIZE], rxq[QSIZE];
static volatile uint8_t txq_in, txq_out, rxq_in, rxq_out;

static uint16_t phase, step = MARK, baud, rx_baud, last_cap, tx_sr;
static uint16_t last_period = PERIOD(1650);     /* last in-band RX period */
static uint8_t tx_cnt, rx_cnt, rx_sr, level = 1, cd_cnt, quiet;

uint8_t line_put(uint8_t c)
{
    uint8_t next = NEXT(txq_in);
    if (next == txq_out)
        return 0;
    txq[txq_in] = c;
    txq_in = next;
    return 1;
}

int16_t line_get(void)
{
    if (rxq_out == rxq_in)
        return -1;
    uint8_t c = rxq[rxq_out];
    rxq_out = NEXT(rxq_out);
    return c;
}

void line_flush(void)
{
    rxq_out = rxq_in;
}

void __interrupt() isr(void)
{
    uint16_t prev;

    if (CCP2IF) {
        CCP2IF = 0;
        uint16_t cap = CCPR2;
        uint16_t period = cap - last_cap;
        {
            uint8_t b;
            if (period > PERIOD(700))
                b = 0;
            else if (period > PERIOD(1300))
                b = 1;
            else if (period > PERIOD(1500))
                b = 2;
            else if (period > PERIOD(1750))
                b = 3;
            else if (period >= PERIOD(2000))
                b = 4;
            else if (period >= PERIOD(2400))
                b = 5;
            else
                b = 6;
            if (rx_hist[b] != 0xFFFF)
                rx_hist[b]++;
        }
        /* chatter filter, same as src/modem.c: bucket 6 edges are dropped */
        if (period < PERIOD(2400))
            period = 0;
        else
            last_cap = cap;
        /* 2100 Hz answer tone and noise fall outside 1500..2000 Hz */
        if (period >= PERIOD(2000) && period <= PERIOD(1500)) {
            /* pair decision, same as src/modem.c */
            level = period + last_period > 2 * PERIOD(1750);
            last_period = period;
            quiet = 0;
            if (cd_cnt != CD_ON)
                cd_cnt++;
            else
                carrier = 1;
        }
    }

    if (!TMR2IF)
        return;
    TMR2IF = 0;

    uint8_t d = 128;                            /* VREF, silence */
    if (tx_on) {
        phase += step;
        d = sine[phase >> 8];
    }
    CCPR1L = d >> 2;
    CCP1CON = 0x0C | (d << 4 & 0x30);           /* PWM mode + duty LSBs */

    prev = baud;
    baud += STEP(BAUD);
    if (baud < prev) {                          /* one bit time */
        ticks++;
        if (quiet < CD_OFF)
            quiet++;
        else
            carrier = cd_cnt = 0, level = 1;
        LATDbits.LATD1 = carrier;               /* LED_CD */

        if (!tx_on)
            txq_out = txq_in, tx_cnt = 0;
        if (!tx_cnt && txq_out != txq_in) {
            tx_sr = (uint16_t)txq[txq_out] << 1 | 0x200;   /* start, 8N1, stop */
            txq_out = NEXT(txq_out);
            tx_cnt = 10;
        }
        step = MARK;
        if (tx_cnt) {
            tx_cnt--;
            if (!(tx_sr & 1))
                step = SPACE;
            tx_sr >>= 1;
        }
    }

    if (!rx_cnt) {
        if (!level && carrier)                  /* start bit edge */
            rx_cnt = 10, rx_baud = 0x8000;      /* first sample half a bit later */
        return;
    }
    prev = rx_baud;
    rx_baud += STEP(BAUD);
    if (rx_baud >= prev)
        return;
    if (--rx_cnt == 9) {
        if (level)
            rx_cnt = 0;                         /* glitch, not a start bit */
    } else if (rx_cnt) {
        rx_sr >>= 1;
        if (level)
            rx_sr |= 0x80;
    } else if (level && NEXT(rxq_in) != rxq_out) {  /* stop bit ok */
        rxq[rxq_in] = rx_sr;
        rxq_in = NEXT(rxq_in);
    }
}

void modem_init(void)
{
    CCPR1L = 128 >> 2;
    CCP1CON = 0x0C;     /* PWM on RC2 */
    PR2 = 63;
    T2CON = 0x3C;       /* on, prescale 1:1, postscale 1:8 */
    T1CON = 0x81;       /* on, FCY, 16-bit; also the CCP2 time base */
    CCP2CON = 0x05;     /* capture every rising edge on RC1 */
    TMR2IE = 1;
    CCP2IE = 1;
    PEIE = 1;
    GIE = 1;
}
