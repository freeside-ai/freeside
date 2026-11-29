//go:build darwin && cgo

// cordon_stand_in shows the stand-in's window on the calling thread, which
// must be the process's main one, and runs it until the process ends. It
// returns only when no window can be shown.
int cordon_stand_in(int log, int red, int green, int blue, double side);
