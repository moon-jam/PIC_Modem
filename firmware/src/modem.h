#ifndef MODEM_H
#define MODEM_H

#include <stdint.h>

#define BAUD 300u                   /* V.21 bit rate; ticks counts these bit times */

enum proto { NONE, V21, V22, V23 };

extern volatile uint8_t ticks;      /* ISR: +1 every V.21 bit time, 1/300 s */
extern volatile uint8_t carrier;    /* ISR: remote V.21 1650/1850 Hz tone present */
extern volatile uint8_t proto;      /* main: V21 and V23 send their FSK tones from the line_put queue */

void modem_init(void);
uint8_t line_put(uint8_t c);        /* main: queue a byte to send, 0 if full */
int16_t line_get(void);             /* main: next V.21 byte received, -1 if none */

#endif
