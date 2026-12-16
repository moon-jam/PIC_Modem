/* ISR timing bench for the MPLAB simulator (MDB). Forces a worst case and lets
 * tools measure every interrupt from its RB2 = 1 write to its RB2 = 0 write.
 *   BENCH=1: dialing. V.22 ADC sampling plus a CCP2 capture in every interrupt.
 *   BENCH=3: no interrupts; times the main-side symbol() (watch "mark").
 *   BENCH=2: V.22 data. TX full of 180-degree steps (I and Q both cross-fade),
 *            RX running, a timing nudge at every symbol, CCP2 off.
 * Build (from build/isrbench), e.g.:
 *   xc8-cc -mcpu=18F4520 -mdfp=<DFP> -Os -DBENCH=2 ../../test/isrbench.c ../../src/modem.c ../../src/v23.c -o isrbench.elf
 */
#include <xc.h>
#include <stdint.h>
#include "../src/modem.h"
#include "../src/v22.c"             /* its statics, to keep the queues full */

#pragma config OSC = HSPLL, FCMEN = OFF, IESO = OFF, PWRT = ON, WDT = OFF
#pragma config PBADEN = OFF, CCP2MX = PORTC, MCLRE = ON, LVP = OFF, XINST = OFF

#if BENCH == 4 || BENCH == 5
/* BENCH=4: time v22_isr_tx() alone; BENCH=5: v22_isr_rx() alone (watch "mark") */
volatile uint8_t mark;
void main(void)
{
    int16_t x = 0;
    v22_start(0);
    for (;;) {
        while (((dq_in + 1) & (DQ - 1)) != dq_out) {
            dq[dq_in] = 2;
            dq_in = (dq_in + 1) & (DQ - 1);
        }
        if (sq_out != sq_in)
            sq_out = sq_in, rx_adj = 16;
        x += 97;
        mark = 1;
#if BENCH == 4
        CCPR1L = v22_isr_tx();
#else
        v22_isr_rx(x & 0x1FF);
#endif
        mark = 0;
    }
}
#elif BENCH == 3
/* BENCH=3: no interrupts; time one main-side symbol() between two writes of mark */
volatile uint8_t mark;
void main(void)
{
    int16_t k = 0;
    v22_start(0);
    state = V22_DATA;
    v22_cd = 1;
    for (;;) {
        k += 1237;
        mark = 1;
        symbol(k, (int16_t)(k * 3), (int16_t)(k ^ 0x5A5A), (int16_t)-k);
        mark = 0;
    }
}
#else
void main(void)
{
    ADCON1 = 0x0E;
    LATA = LATB = LATC = LATD = LATE = 0;
    TRISA = 0x01;
    TRISB = 0xC0;
    TRISC = 0xFA;
    TRISD = 0x00;
    modem_init();
    v22_start(0);
#if BENCH == 2
    CCP2IE = 0;
    v22_tx = 1;
#endif
    for (;;) {
        while (((dq_in + 1) & (DQ - 1)) != dq_out) {
            dq[dq_in] = 2;
            dq_in = (dq_in + 1) & (DQ - 1);
        }
        if (sq_out != sq_in) {      /* a symbol came in: nudge once, like symbol() */
            sq_out = sq_in;
            rx_adj = 16;
        }
#if BENCH == 1
        PIR2bits.CCP2IF = 1;
#endif
    }
}
#endif
