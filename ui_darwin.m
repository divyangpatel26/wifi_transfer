// Native macOS window: an NSWindow hosting a WKWebView that shows the local
// WiFi Transfer page, plus a standard menu bar, Dock behaviour and pickers.

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#include <stdlib.h>
#include <string.h>
#include "ui_darwin.h"

static NSWindow *gWindow;
static WKWebView *gWeb;
static NSString *gURL;

static void onMain(dispatch_block_t block) {
    if ([NSThread isMainThread]) block();
    else dispatch_sync(dispatch_get_main_queue(), block);
}

@interface WTDelegate : NSObject <NSApplicationDelegate, NSWindowDelegate, WKUIDelegate, WKNavigationDelegate>
@end

@implementation WTDelegate

- (void)applicationDidFinishLaunching:(NSNotification *)note {
    NSRect frame = NSMakeRect(0, 0, 1080, 740);
    gWindow = [[NSWindow alloc] initWithContentRect:frame
                                          styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
                                                    NSWindowStyleMaskMiniaturizable | NSWindowStyleMaskResizable
                                            backing:NSBackingStoreBuffered
                                              defer:NO];
    gWindow.title = @"WiFi Transfer";
    gWindow.contentMinSize = NSMakeSize(820, 600);
    gWindow.delegate = self;
    gWindow.releasedWhenClosed = NO;
    [gWindow center];
    [gWindow setFrameAutosaveName:@"MainWindow"]; // remembers size and position

    WKWebViewConfiguration *cfg = [[WKWebViewConfiguration alloc] init];
    gWeb = [[WKWebView alloc] initWithFrame:frame configuration:cfg];
    gWeb.UIDelegate = self;
    gWeb.navigationDelegate = self;
    gWeb.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
    gWindow.contentView = gWeb;

    [gWeb loadRequest:[NSURLRequest requestWithURL:[NSURL URLWithString:gURL]]];
    [gWindow makeKeyAndOrderFront:nil];
    [NSApp activateIgnoringOtherApps:YES];
}

- (BOOL)applicationShouldTerminateAfterLastWindowClosed:(NSApplication *)app {
    return YES; // closing the window stops sharing, like on Windows
}

- (BOOL)applicationShouldHandleReopen:(NSApplication *)app hasVisibleWindows:(BOOL)visible {
    [gWindow makeKeyAndOrderFront:nil];
    return YES;
}

// <input type="file">: WKWebView shows no picker unless the app provides one.
- (void)webView:(WKWebView *)webView
    runOpenPanelWithParameters:(WKOpenPanelParameters *)params
              initiatedByFrame:(WKFrameInfo *)frame
             completionHandler:(void (^)(NSArray<NSURL *> *))done {
    NSOpenPanel *panel = [NSOpenPanel openPanel];
    panel.canChooseFiles = YES;
    panel.canChooseDirectories = NO;
    panel.allowsMultipleSelection = params.allowsMultipleSelection;
    panel.prompt = @"Send";
    panel.message = @"Choose files to send to your phone";
    [panel beginSheetModalForWindow:gWindow completionHandler:^(NSModalResponse r) {
        done(r == NSModalResponseOK ? panel.URLs : nil);
    }];
}

// Anything that isn't the app's own page opens in the default browser.
- (void)webView:(WKWebView *)webView
    decidePolicyForNavigationAction:(WKNavigationAction *)action
                    decisionHandler:(void (^)(WKNavigationActionPolicy))decide {
    NSURL *u = action.request.URL;
    NSString *host = u.host ?: @"";
    if ([u.scheme isEqualToString:@"about"] || [u.scheme isEqualToString:@"blob"] ||
        [host isEqualToString:@"127.0.0.1"] || [host isEqualToString:@"localhost"]) {
        decide(WKNavigationActionPolicyAllow);
        return;
    }
    [[NSWorkspace sharedWorkspace] openURL:u];
    decide(WKNavigationActionPolicyCancel);
}

- (WKWebView *)webView:(WKWebView *)webView
    createWebViewWithConfiguration:(WKWebViewConfiguration *)cfg
               forNavigationAction:(WKNavigationAction *)action
                    windowFeatures:(WKWindowFeatures *)features {
    if (action.request.URL) [[NSWorkspace sharedWorkspace] openURL:action.request.URL];
    return nil;
}

- (void)webView:(WKWebView *)webView
    runJavaScriptAlertPanelWithMessage:(NSString *)message
                      initiatedByFrame:(WKFrameInfo *)frame
                     completionHandler:(void (^)(void))done {
    NSAlert *a = [[NSAlert alloc] init];
    a.messageText = message;
    [a beginSheetModalForWindow:gWindow completionHandler:^(NSModalResponse r) { done(); }];
}

- (void)webView:(WKWebView *)webView
    runJavaScriptConfirmPanelWithMessage:(NSString *)message
                        initiatedByFrame:(WKFrameInfo *)frame
                       completionHandler:(void (^)(BOOL))done {
    NSAlert *a = [[NSAlert alloc] init];
    a.messageText = message;
    [a addButtonWithTitle:@"OK"];
    [a addButtonWithTitle:@"Cancel"];
    [a beginSheetModalForWindow:gWindow completionHandler:^(NSModalResponse r) {
        done(r == NSAlertFirstButtonReturn);
    }];
}

// The page failed to load (should not happen): retry shortly.
- (void)webView:(WKWebView *)webView didFailProvisionalNavigation:(WKNavigation *)nav withError:(NSError *)error {
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, NSEC_PER_SEC / 2), dispatch_get_main_queue(), ^{
        [gWeb loadRequest:[NSURLRequest requestWithURL:[NSURL URLWithString:gURL]]];
    });
}

- (void)reload:(id)sender {
    [gWeb reload];
}

@end

static NSMenuItem *addItem(NSMenu *menu, NSString *title, SEL action, NSString *key) {
    NSMenuItem *item = [[NSMenuItem alloc] initWithTitle:title action:action keyEquivalent:key];
    [menu addItem:item];
    return item;
}

static void buildMenu(id delegate) {
    NSMenu *bar = [[NSMenu alloc] init];
    NSString *name = @"WiFi Transfer";

    NSMenuItem *appItem = [[NSMenuItem alloc] init];
    NSMenu *app = [[NSMenu alloc] initWithTitle:name];
    addItem(app, [@"About " stringByAppendingString:name], @selector(orderFrontStandardAboutPanel:), @"");
    [app addItem:[NSMenuItem separatorItem]];
    addItem(app, [@"Hide " stringByAppendingString:name], @selector(hide:), @"h");
    NSMenuItem *others = addItem(app, @"Hide Others", @selector(hideOtherApplications:), @"h");
    others.keyEquivalentModifierMask = NSEventModifierFlagCommand | NSEventModifierFlagOption;
    addItem(app, @"Show All", @selector(unhideAllApplications:), @"");
    [app addItem:[NSMenuItem separatorItem]];
    addItem(app, [@"Quit " stringByAppendingString:name], @selector(terminate:), @"q");
    appItem.submenu = app;
    [bar addItem:appItem];

    NSMenuItem *editItem = [[NSMenuItem alloc] init];
    NSMenu *edit = [[NSMenu alloc] initWithTitle:@"Edit"];
    addItem(edit, @"Undo", @selector(undo:), @"z");
    NSMenuItem *redo = addItem(edit, @"Redo", @selector(redo:), @"z");
    redo.keyEquivalentModifierMask = NSEventModifierFlagCommand | NSEventModifierFlagShift;
    [edit addItem:[NSMenuItem separatorItem]];
    addItem(edit, @"Cut", @selector(cut:), @"x");
    addItem(edit, @"Copy", @selector(copy:), @"c");
    addItem(edit, @"Paste", @selector(paste:), @"v");
    addItem(edit, @"Select All", @selector(selectAll:), @"a");
    editItem.submenu = edit;
    [bar addItem:editItem];

    NSMenuItem *viewItem = [[NSMenuItem alloc] init];
    NSMenu *view = [[NSMenu alloc] initWithTitle:@"View"];
    NSMenuItem *reload = addItem(view, @"Reload", @selector(reload:), @"r");
    reload.target = delegate;
    viewItem.submenu = view;
    [bar addItem:viewItem];

    NSMenuItem *winItem = [[NSMenuItem alloc] init];
    NSMenu *win = [[NSMenu alloc] initWithTitle:@"Window"];
    addItem(win, @"Minimize", @selector(performMiniaturize:), @"m");
    addItem(win, @"Zoom", @selector(performZoom:), @"");
    addItem(win, @"Close", @selector(performClose:), @"w");
    winItem.submenu = win;
    [bar addItem:winItem];
    NSApp.windowsMenu = win;

    NSApp.mainMenu = bar;
}

static WTDelegate *gDelegate;

void wt_run(const char *url) {
    @autoreleasepool {
        gURL = [NSString stringWithUTF8String:url];
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
        gDelegate = [[WTDelegate alloc] init];
        NSApp.delegate = gDelegate;
        buildMenu(gDelegate);
        [NSApp run];
    }
}

void wt_activate(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        [NSApp activateIgnoringOtherApps:YES];
        if (gWindow.miniaturized) [gWindow deminiaturize:nil];
        [gWindow makeKeyAndOrderFront:nil];
    });
}

void wt_attention(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (!NSApp.active) [NSApp requestUserAttention:NSInformationalRequest];
    });
}

char *wt_pick_folder(const char *start) {
    __block char *result = NULL;
    NSString *startPath = start ? [NSString stringWithUTF8String:start] : nil;
    onMain(^{
        NSOpenPanel *panel = [NSOpenPanel openPanel];
        panel.canChooseFiles = NO;
        panel.canChooseDirectories = YES;
        panel.canCreateDirectories = YES;
        panel.allowsMultipleSelection = NO;
        panel.prompt = @"Use This Folder";
        panel.message = @"Choose where WiFi Transfer saves and shares files";
        if (startPath) panel.directoryURL = [NSURL fileURLWithPath:startPath isDirectory:YES];
        [NSApp activateIgnoringOtherApps:YES];
        if ([panel runModal] == NSModalResponseOK && panel.URL.path) {
            result = strdup(panel.URL.path.fileSystemRepresentation);
        }
    });
    return result;
}

void wt_alert(const char *message) {
    NSString *msg = [NSString stringWithUTF8String:message];
    onMain(^{
        [NSApplication sharedApplication];
        NSAlert *a = [[NSAlert alloc] init];
        a.alertStyle = NSAlertStyleCritical;
        a.messageText = @"WiFi Transfer";
        a.informativeText = msg;
        [NSApp activateIgnoringOtherApps:YES];
        [a runModal];
    });
}
