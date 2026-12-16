#ifndef V23_H
#define V23_H

/* ITU-T V.23 mode 2 receiver for the calling modem: 1200 bit/s from the
 * answerer, mark 1300 Hz, space 2100 Hz, timed from the RX_CMP edges that
 * CCP2 captures. Our 75 bit/s back channel goes out through modem.c.
 * Portable C: no SFRs, so tools/v23sim.c runs this same file on a PC. */

#include <stdint.h>

void v23_isr_edge(uint16_t t);      /* TMR1 time (FCY) of every RX_CMP edge, rising and falling */
void v23_isr_tick(void);            /* every interrupt (FS): carrier timeout and the 8N1 receiver */

extern volatile uint8_t v23_rx;     /* main: 1 = ISR feeds edges and ticks */
extern volatile uint8_t v23_cd;     /* ISR: remote V.23 carrier present (LED_CD) */

/* main side */
void v23_start(void);               /* ATD: listen for a V.23 answerer */
void v23_stop(void);
int16_t v23_get(void);              /* next received byte, -1 if none */

#endif
