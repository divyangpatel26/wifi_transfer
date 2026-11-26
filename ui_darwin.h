// Native macOS window for WiFi Transfer (implemented in ui_darwin.m).
#ifndef WT_UI_DARWIN_H
#define WT_UI_DARWIN_H

void wt_run(const char *url);                // shows the window; never returns
void wt_activate(void);                      // brings the app to the front
void wt_attention(void);                     // bounces the Dock icon if in background
char *wt_pick_folder(const char *start);     // folder chooser; NULL if cancelled (free result)
void wt_alert(const char *message);          // error dialog

#endif
