//go:build darwin && cgo

#include <stddef.h>
#include <stdint.h>

// Each fills err, size bytes, and returns nonzero when it fails. A capture
// that worked gives the color at the window's center.
int cordon_capture_screenkit(uint32_t window, int rgb[3], char *err, size_t size);
int cordon_capture_window_list(uint32_t window, int rgb[3], char *err, size_t size);
int cordon_ax_press(int pid, char *err, size_t size);
int cordon_ax_set_value(int pid, const char *text, char *err, size_t size);
// cordon_front_window gives the window a click at the point would land in.
int cordon_front_window(double x, double y, uint32_t *window, char *err, size_t size);
// cordon_screen_windows gives the windows on screen, front to back, as JSON
// the caller frees.
char *cordon_screen_windows(char *err, size_t size);
