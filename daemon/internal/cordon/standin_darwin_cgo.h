//go:build darwin && cgo

#include <CoreGraphics/CoreGraphics.h>

// cordon_stand_in shows the stand-in's window on the calling thread, which
// must be the process's main one, and runs it until the process ends. It
// returns only when no window can be shown.
int cordon_stand_in(int log, int red, int green, int blue, double side);

// cordon_window_click makes a mouse event at the center of another process's
// window, side points square, for CGEventPostToPid. The caller releases it.
CGEventRef cordon_window_click(CGEventType type, unsigned window, double side);
