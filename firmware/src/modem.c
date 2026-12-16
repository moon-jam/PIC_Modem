#include <xc.h>
#include "modem.h"
#include "v22.h"
#include "v23.h"
#include "sine.h"

/* TMR2 runs the CCP1 PWM at 10 MHz / 64 = 156.25 kHz (PR2 = 63, 8-bit duty).
 * Its 1:8 postscaler interrupts at FS, the DDS sample rate. */
#define FCY     10000000UL
#define FS      19531.25
#define STEP(f) ((uint16_t)((f) * 65536.0 / FS + 0.5))
#define MARK21  STEP(980)
#define SPACE21 STEP(1180)
#define MARK23  STEP(390)
#define SPACE23 STEP(450)

/* TMR1 counts at FCY, so a capture-to-capture difference is one RX_CMP period. */
#define PERIOD(f) ((uint16_t)(FCY / (f)))
#define CD_ON   255     /* valid periods before carrier on, about 150 ms */
#define CD_OFF  6       /* bit times without a valid period before carrier off */

#define QSIZE   64      /* power of two */
#define NEXT(i) (((i) + 1) & (QSIZE - 1))

volatile uint8_t ticks, carrier, proto;

/* Each index has one writer: *_in by the producer, *_out by the consumer. */
static uint8_t txq[QSIZE], rxq[QSIZE];
static volatile uint8_t txq_in, txq_out, rxq_in, rxq_out;

static uint16_t phase, step, baud, rx_baud, last_cap, tx_sr;
static uint16_t last_period = PERIOD(1650);     /* last in-band RX period */
static uint8_t tx_cnt, tx_space, rx_cnt, rx_sr, level = 1, cd_cnt, quiet;
static uint8_t adc_odd;             /* V.22 samples RX_FILT every 2nd interrupt */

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

/* V.21 receive: sample the demodulated level once per bit, 8N1 */
static void v21_rx(void)
{
    uint16_t prev;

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

void __interrupt() isr(void)
{
    uint16_t prev;
    int16_t x = 0;
    uint8_t sample = 0, p = proto;

    LATBbits.LATB2 = 1;                         /* RB2 high while the ISR runs: scope it for CPU load */
    if (TMR2IF && v22_rx && (adc_odd ^= 1)) {   /* first thing, so the sample time is steady */
        x = (int16_t)ADRES - 512;
        ADCON0bits.GO_nDONE = 1;
        sample = 1;
    }

    if (CCP2IF) {
        uint16_t cap = CCPR2;
        uint8_t rose = CCP2CON & 1;
        /* V.23 times both edges, alternating. Reading RC1 instead can catch
         * comparator chatter and skip an edge. A mode change can set CCP2IF,
         * so clear it after. */
        CCP2CON = v23_rx ? CCP2CON ^ 1 : 0x05;
        CCP2IF = 0;
        if (v23_rx)
            v23_isr_edge(cap);
        if (rose && p != V23) {
            uint16_t period = cap - last_cap;
            /* Chatter filter: the comparator can toggle several times per crossing
             * (TX PWM ripple), giving extra edges a few us apart. Drop any edge
             * sooner than 2400 Hz after the last kept one and measure from that
             * one. Real tones are slower: 2100 Hz answer tone = 476 us. */
            if (period < PERIOD(2400))
                period = 0;
            else
                last_cap = cap;
            /* 2100 Hz answer tone and noise fall outside 1500..2000 Hz */
            if (period >= PERIOD(2000) && period <= PERIOD(1500)) {
                /* 1650 Hz mark = 1. Decide on this period plus the last in-band one:
                 * an edge that comes early makes one period short and the next long
                 * by the same amount, so a pair tolerates twice the jitter. */
                level = period + last_period > 2 * PERIOD(1750);
                last_period = period;
                quiet = 0;
                if (cd_cnt != CD_ON)
                    cd_cnt++;
                else
                    carrier = 1;
            }
        }
    }

    if (!TMR2IF) {
        LATBbits.LATB2 = 0;
        return;
    }
    TMR2IF = 0;

    uint8_t d = 128;                            /* VREF, silence */
    if (v22_tx)
        d = v22_isr_tx();
    else if (p == V21 || p == V23) {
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
        LATDbits.LATD1 = carrier | v22_cd | v23_cd;     /* LED_CD */

        if (p == V21 || (p == V23 && !(ticks & 3))) {  /* V.23 sends 75 bit/s: every 4th bit time */
            if (!tx_cnt && txq_out != txq_in) {
                tx_sr = (uint16_t)txq[txq_out] << 1 | 0x200;   /* start, 8N1, stop */
                txq_out = NEXT(txq_out);
                tx_cnt = 10;
            }
            tx_space = 0;
            if (tx_cnt) {
                tx_cnt--;
                tx_space = !(tx_sr & 1);
                tx_sr >>= 1;
            }
        } else if (p != V23)
            txq_out = txq_in, tx_cnt = tx_space = 0;
        step = p == V23 ? (tx_space ? SPACE23 : MARK23) : (tx_space ? SPACE21 : MARK21);
    }

    v21_rx();
    if (v23_rx)
        v23_isr_tick();
    if (sample)
        v22_isr_rx(x);
    LATBbits.LATB2 = 0;
}

void modem_init(void)
{
    ADCON0 = 0x01;      /* AN0 = RX_FILT, ADC on */
    ADCON2 = 0xAE;      /* right-justified, 12 TAD acquisition, Fosc/64: ~37 us per sample */
    ADCON0bits.GO_nDONE = 1;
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
