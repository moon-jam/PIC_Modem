#include "v23.h"

#define FCY       10000000UL
#define FS        19531.25
#define PERIOD(f) ((uint16_t)(FCY / (f)))
#define CHATTER   1500      /* 150 us: closer edges are comparator chatter */
#define CD_ON_EDGES  255
#define CD_OFF_TICKS 255
#define BIT_STEP  ((uint16_t)(65536 * 1200 / FS + 0.5))
#define RQ        32        /* power of two */

volatile uint8_t v23_rx, v23_cd;

static uint16_t last_edge, half, uart_acc;
static uint8_t mark, run, gap, uart_cnt, uart_sr;
static uint8_t rq[RQ];
static volatile uint8_t q_in, q_out;

void v23_isr_edge(uint16_t t)
{
    uint16_t h = t - last_edge, full;

    if (h < CHATTER)
        return;
    last_edge = t;
    if (h > PERIOD(900))
        h = PERIOD(900);            /* a gap; also keeps the sum below in 16 bits */
    full = h + half;                /* a full period cancels the comparator's uneven duty */
    half = h;
    if (full < PERIOD(900)) {
        gap = 0;
        mark = full > PERIOD(1700);
        if (v23_cd)
            return;
        if (full > PERIOD(1500)) {
            if (++run == CD_ON_EDGES)
                v23_cd = 1;
        } else if (!mark)
            run = 0;                /* a space: the 2100 Hz answer tone is no carrier */
    }
}

void v23_isr_tick(void)
{
    uint16_t prev;

    if (!v23_cd)
        return;
    if (gap != CD_OFF_TICKS)
        gap++;
    else
        v23_cd = run = 0;

    if (!uart_cnt) {
        if (!mark)
            uart_cnt = 10, uart_acc = 0x8000 - BIT_STEP;
        return;
    }
    prev = uart_acc;
    uart_acc += BIT_STEP;
    if (uart_acc >= prev)
        return;
    if (--uart_cnt == 9) {
        if (mark)
            uart_cnt = 0;           /* glitch, not a start bit */
    } else if (uart_cnt) {
        uart_sr >>= 1;
        if (mark)
            uart_sr |= 0x80;
    } else if (mark) {
        uint8_t n = (uint8_t)((q_in + 1) & (RQ - 1));
        if (n != q_out) {
            rq[q_in] = uart_sr;
            q_in = n;
        }
    }
}

void v23_start(void)
{
    v23_rx = v23_cd = 0;
    half = PERIOD(900);
    mark = 1;
    run = gap = uart_cnt = 0;
    q_in = q_out = 0;
    v23_rx = 1;
}

void v23_stop(void)
{
    v23_rx = v23_cd = 0;
}

int16_t v23_get(void)
{
    uint8_t c;

    if (q_out == q_in)
        return -1;
    c = rq[q_out];
    q_out = (uint8_t)((q_out + 1) & (RQ - 1));
    return c;
}
