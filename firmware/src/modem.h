#ifndef MODEM_H
#define MODEM_H

#include <stdint.h>

#define BAUD 300u                   /* line bit rate; ticks counts bit times */

extern volatile uint8_t ticks;      /* ISR: +1 every bit time */
extern volatile uint8_t carrier;    /* ISR: remote 1650/1850 Hz tone present */
extern volatile uint8_t tx_on;      /* main: send our 980/1180 Hz tone */

void modem_init(void);
uint8_t line_put(uint8_t c);        /* main: queue a byte to send, 0 if full */
int16_t line_get(void);             /* main: next received byte, -1 if none */
void line_flush(void);              /* main: drop received bytes */

#endif
