#import "_cgo_export.h"
#import "controls_darwin.h"
#import "file_queue_darwin.h"
#import "history_darwin.h"
#import "import_darwin.h"
#import "indicator_darwin.h"
#import "microphone_darwin.h"
#import "output_darwin.h"
#import "observation_darwin.h"
#import "pasteboard_darwin.h"
#import "shortcut_darwin.h"
#import "subtitles_darwin.h"
#import "writing_darwin.h"
#import <AVFoundation/AVFoundation.h>
#import <AudioToolbox/AudioToolbox.h>
#import <Carbon/Carbon.h>
#import <Cocoa/Cocoa.h>
#import <os/log.h>

void nativeStatus(char *s, int active);
void nativeNotice(char *s);
static NSString *str(const char *s) {
  return [NSString stringWithUTF8String:s] ?: @"";
}
static NSString *option(NSString *key) {
  char *p = goOption((char *)key.UTF8String);
  NSString *s = str(p);
  free(p);
  return s;
}
static void setOption(NSString *key, NSString *v) {
  goSet((char *)key.UTF8String, (char *)v.UTF8String);
}

@interface Capture : NSObject <AVCaptureAudioDataOutputSampleBufferDelegate>
@property long long job;
@end
@implementation Capture
- (void)captureOutput:(AVCaptureOutput *)out
    didOutputSampleBuffer:(CMSampleBufferRef)b
           fromConnection:(AVCaptureConnection *)c {
  const AudioStreamBasicDescription *f =
      CMAudioFormatDescriptionGetStreamBasicDescription(
          CMSampleBufferGetFormatDescription(b));
  CMBlockBufferRef block = CMSampleBufferGetDataBuffer(b);
  if (!f || !block || f->mFormatID != kAudioFormatLinearPCM ||
      f->mSampleRate != 16000 || f->mChannelsPerFrame != 1 ||
      f->mBitsPerChannel != 16 ||
      !(f->mFormatFlags & kAudioFormatFlagIsSignedInteger) ||
      (f->mFormatFlags & kAudioFormatFlagIsBigEndian)) {
    goFail(self.job, "audio_format");
    return;
  }
  size_t length = CMBlockBufferGetDataLength(block);
  if (length % 2) {
    goFail(self.job, "audio_format");
    return;
  }
  uint8_t bytes[3200];
  for (size_t at = 0; at < length;) {
    size_t n = MIN(sizeof(bytes), length - at);
    if (CMBlockBufferCopyDataBytes(block, at, n, bytes) !=
        kCMBlockBufferNoErr) {
      goFail(self.job, "audio_format");
      return;
    }
    goPCM(self.job, bytes, (int)n);
    at += n;
  }
}
@end

// A click on the wave must leave the original editor in front for delivery.
@interface SSRecordPanel : NSPanel
@end
@implementation SSRecordPanel
- (BOOL)canBecomeKeyWindow { return YES; }
@end
@interface SSPreferencesWindow : NSWindow
@end
@implementation SSPreferencesWindow
- (BOOL)canBecomeKeyWindow { return YES; }
- (BOOL)canBecomeMainWindow { return YES; }
@end

@interface Desktop
    : NSObject <NSApplicationDelegate, NSWindowDelegate>
@property NSStatusItem *item;
@property NSString *state;
@property SSWorkIndicator *indicator;
@property SSPasteboardDelivery *pasteDelivery;
@property BOOL terminating;
@property BOOL restoreFailedDuringQuit;
@property SSHistoryWindow *history;
@property SSSubtitleWindow *subtitles;
@property SSWritingWindow *writing;
@property SSImportWindow *importer;
@property BOOL shortcutsLent;
@property NSWindow *controls;
@property SSControlsView *panel;
@property NSWindow *settingsWindow;
@property SSSettingsView *settings;
- (void)showSettings:(id)sender;
@property NSRect lastControlFrame;
@property NSPopUpButton *terms;
@property NSTextField *from;
@property NSTextField *to;
@property SSFileQueueWindow *fileResults;
@property AVCaptureSession *session;
@property NSString *captureDescription;
@property NSArray *captureObservers;
@property Capture *capture;
@property dispatch_queue_t samples;
- (void)updateEscape;
- (void)cancel:(id)sender;
@property long long generation;
@property long long verifiedInputGeneration;
@property NSRunningApplication *target;
@property id focus;
@property NSString *focusFailure;
@property NSUInteger activationCount;
@property NSUInteger recordingActivation;
@property NSInteger recordingBoardChange;
@property id recordingWindow;
@property BOOL recordingUnpublished;
@property BOOL recordingSecure;
@property BOOL busy;
@property BOOL repasting;
@property EventHotKeyRef escape;
@property SSGlobalShortcut *recordingShortcut;
@property SSGlobalShortcut *resultCopyShortcut;
@property NSString *resultCopyKey;
@property BOOL resultCopyEnabled;
@property NSString *resultCopyIssue;
- (void)copyResult:(id)sender;
@property BOOL keyboardReady;
@property BOOL shortcutEnabled;
@property NSString *preferredTrigger;
@end
static Desktop *desk;
static void insertText(long long gen, NSString *text, id manualField, id manualWindow, SSOutputDone complete);

// Missing focus is a meaningful answer. A transport failure, invalid object
// or foreign PID cannot authorize an otherwise unverified paste.
static id elementForPID(AXUIElementRef scope, CFStringRef attribute, pid_t expected, BOOL *valid) {
  if (valid) *valid = NO;
  if (!scope) return nil;
  CFTypeRef raw = NULL;
  AXError error = AXUIElementCopyAttributeValue(scope, attribute, &raw);
  CFRelease(scope);
  id value = CFBridgingRelease(raw);
  if (valid && (error == kAXErrorNoValue || error == kAXErrorAttributeUnsupported))
    *valid = YES;
  pid_t owner = 0;
  if (error != kAXErrorSuccess || !value ||
      CFGetTypeID((__bridge CFTypeRef)value) != AXUIElementGetTypeID() ||
      AXUIElementGetPid((__bridge AXUIElementRef)value, &owner) != kAXErrorSuccess ||
      owner != expected)
    return nil;
  if (valid) *valid = YES;
  return value;
}

static id focusedWindow(pid_t pid) {
  return elementForPID(AXUIElementCreateApplication(pid), kAXFocusedWindowAttribute, pid, NULL);
}
static BOOL safeTextField(AXUIElementRef field);

static id windowEditor(pid_t pid, id original, BOOL *unpublished) {
  id window = focusedWindow(pid);
  if (!window) {
    desk.focusFailure = @"未取得焦點視窗，已存入歷史";
    return nil;
  }
  // Never read the document, title or selected text to locate the editor.
  NSArray *keys = @[@"AXRole", @"AXFocused", @"AXChildren", @"AXSubrole", @"AXProtectedContent"];
  NSTimeInterval deadline = NSProcessInfo.processInfo.systemUptime + .12;
  id candidate = original ?: SSFocusedEditorInWindow(window, ^NSArray *(id node) {
    NSTimeInterval remaining = deadline - NSProcessInfo.processInfo.systemUptime;
    AXUIElementRef element = (__bridge AXUIElementRef)node;
    pid_t owner = 0;
    if (remaining <= 0 || CFGetTypeID(element) != AXUIElementGetTypeID() ||
        AXUIElementGetPid(element, &owner) != kAXErrorSuccess || owner != pid)
      return nil;
    AXUIElementSetMessagingTimeout(element, remaining);
    CFArrayRef result = NULL;
    AXError error = AXUIElementCopyMultipleAttributeValues(
        element, (__bridge CFArrayRef)keys, 0, &result);
    AXUIElementSetMessagingTimeout(element, 0);
    NSArray *values = CFBridgingRelease(result);
    if (error != kAXErrorSuccess || values.count != keys.count ||
        NSProcessInfo.processInfo.systemUptime >= deadline) return nil;
    for (id value in values) {
      if (CFGetTypeID((__bridge CFTypeRef)value) != AXValueGetTypeID()) continue;
      AXError e;
      if (!AXValueGetValue((__bridge AXValueRef)value, kAXValueAXErrorType, &e) ||
          (e != kAXErrorAttributeUnsupported && e != kAXErrorNoValue)) return nil;
    }
    // A hidden focus with an exposed password subrole cannot authorize a
    // window-only paste. Do not inspect AXValue or any of the document.
    if ([values[3] isEqual:@"AXSecureTextField"] || [values[4] isEqual:@YES])
      return @[@"AXSecureTextField", values[1], values[2]];
    return @[values[0], values[1], values[2]];
  }, unpublished);
  if (!candidate) {
    if (unpublished && *unpublished && ![window isEqual:focusedWindow(pid)]) *unpublished = NO;
    desk.focusFailure = NSProcessInfo.processInfo.systemUptime >= deadline
        ? @"視窗焦點讀取逾時，已存入歷史"
        : @"視窗未確認唯一文字焦點，已存入歷史";
    return nil;
  }
  desk.focusFailure = @"欄位未通過焦點核對，已存入歷史";
  AXUIElementRef field = (__bridge AXUIElementRef)candidate;
  if (!safeTextField(field) ||
      ![window isEqual:elementForPID((AXUIElementRef)CFRetain(field), kAXWindowAttribute, pid, NULL)] ||
      ![window isEqual:focusedWindow(pid)]) return nil;
  CFTypeRef raw = NULL;
  AXError error = AXUIElementCopyAttributeValue(field, kAXFocusedAttribute, &raw);
  id active = CFBridgingRelease(raw);
  return error == kAXErrorSuccess && [active isEqual:@YES] ? candidate : nil;
}

static NSString *editorRole(id element) {
  if (!element) return nil;
  CFTypeRef raw = NULL;
  AXError err = AXUIElementCopyAttributeValue((__bridge AXUIElementRef)element, kAXRoleAttribute, &raw);
  id role = CFBridgingRelease(raw);
  return err == kAXErrorSuccess && [role isKindOfClass:NSString.class] ? role : nil;
}

static id focused(NSRunningApplication *app, id original, BOOL *unpublished) {
  if (unpublished) *unpublished = NO;
  if (!app || app.terminated || !AXIsProcessTrusted())
    return nil;
  pid_t pid = app.processIdentifier;
  NSWorkspace *workspace = NSWorkspace.sharedWorkspace;
  if (pid <= 0 || workspace.frontmostApplication.processIdentifier != pid)
    return nil;
  BOOL validApp = NO, validSystem = NO;
  id element = elementForPID(AXUIElementCreateApplication(pid), kAXFocusedUIElementAttribute,
                             pid, &validApp);
  // A container can represent an editor that has not been published yet.
  // Keep specific controls, including buttons, for explicit rejection.
  if (SSFocusContainer(editorRole(element)) && safeTextField((__bridge AXUIElementRef)element))
    element = nil;
  if (!element && workspace.frontmostApplication.processIdentifier == pid) {
    element = elementForPID(AXUIElementCreateSystemWide(), kAXFocusedUIElementAttribute,
                            pid, &validSystem);
    if (SSFocusContainer(editorRole(element)) && safeTextField((__bridge AXUIElementRef)element))
      element = nil;
  }
  BOOL empty = NO;
  if (!element && workspace.frontmostApplication.processIdentifier == pid)
    element = windowEditor(pid, original, &empty);
  if (workspace.frontmostApplication.processIdentifier != pid) return nil;
  if (unpublished) *unpublished = validApp && validSystem && empty;
  return element;
}
// Electron may not publish its web editor until assistive technology
// requests the accessibility tree. Start that work before the hotkey.
static void prepareComposer(NSRunningApplication *app, BOOL manual) {
  if (!SSWebEditorApp(app.bundleIdentifier) ||
      app.terminated || !AXIsProcessTrusted() ||
      NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier != app.processIdentifier)
    return;
  NSInteger flags = goOutputFlags();
  if (flags < 0 || (!manual && !(flags & SSOutputPaste)))
    return;
  AXUIElementRef root = AXUIElementCreateApplication(app.processIdentifier);
  if (!root)
    return;
  SSRequestEditorTree(app.bundleIdentifier, ^AXError(NSString *attribute) {
    AXError error = AXUIElementSetAttributeValue(root, (__bridge CFStringRef)attribute, kCFBooleanTrue);
    os_log_debug(OS_LOG_DEFAULT, "SpeakSlow editor app=%{public}@ request=%{public}@ status=%d",
                 app.bundleIdentifier, attribute, error);
    return error;
  });
  CFRelease(root);
}

static OSStatus pressed(EventHandlerCallRef next, EventRef event, void *data) {
  EventHotKeyID key = {0};
  GetEventParameter(event, kEventParamDirectObject, typeEventHotKeyID, NULL,
                    sizeof(key), NULL, &key);
  BOOL down = GetEventKind(event) == kEventHotKeyPressed;
  if (key.signature == 'SpCp')
    return [desk.resultCopyShortcut carbonEvent:key.id
                                  pressed:down
                                     time:GetEventTime(event)]
               ? noErr
               : eventNotHandledErr;
  if (key.signature != 'SpV3')
    return eventNotHandledErr;
  if (key.id == 2) {
    if (down) [desk cancel:nil];
    return noErr;
  }
  return [desk.recordingShortcut carbonEvent:key.id
                                     pressed:down
                                        time:GetEventTime(event)]
             ? noErr
             : eventNotHandledErr;
}
static OSStatus registerKey(UInt32 key, UInt32 mods, int ident,
                            EventHotKeyRef *ref) {
  return RegisterEventHotKey(key, mods, (EventHotKeyID){'SpV3', ident},
                             GetApplicationEventTarget(), 0, ref);
}
static NSArray<AVCaptureDevice *> *devices(void) {
  return [AVCaptureDeviceDiscoverySession
             discoverySessionWithDeviceTypes:@[
               AVCaptureDeviceTypeMicrophone, AVCaptureDeviceTypeExternal
             ]
                                   mediaType:AVMediaTypeAudio
                                    position:AVCaptureDevicePositionUnspecified]
      .devices;
}
@implementation Desktop
- (void)applicationDidFinishLaunching:(NSNotification *)n {
  self.state = @"就緒";
  self.samples = dispatch_queue_create("com.speakslow.candidate.capture",
                                       DISPATCH_QUEUE_SERIAL);
  self.item = [[NSStatusBar systemStatusBar]
      statusItemWithLength:NSVariableStatusItemLength];
  NSImage *trayIcon = [NSImage imageNamed:@"trayTemplate"];
  trayIcon.template = YES;
  self.item.button.image = trayIcon;
  self.item.button.toolTip = @"聲聲慢";
  [self.item.button setAccessibilityLabel:@"SpeakSlow"];
  self.item.menu = SSStatusMenu(self);
  __weak Desktop *owner = self;
  self.recordingShortcut =
      [[SSGlobalShortcut alloc] initWithSignature:'SpV3'
                                           action:^{
                                             [owner toggle:nil];
                                           }];
  EventTypeSpec events[] = {{kEventClassKeyboard, kEventHotKeyPressed},
                            {kEventClassKeyboard, kEventHotKeyReleased}};
  self.keyboardReady =
      InstallApplicationEventHandler(&pressed, 2, events, NULL, NULL) == noErr;
  [self reloadShortcut];
  self.resultCopyShortcut =
      [[SSGlobalShortcut alloc] initWithSignature:'SpCp'
                                           action:^{
                                             [owner copyResult:nil];
                                           }];
  [self reloadCopyShortcut];
  [NSNotificationCenter.defaultCenter
      addObserver:self
         selector:@selector(keyboardLayoutChanged:)
             name:NSTextInputContextKeyboardSelectionDidChangeNotification
           object:nil];
  self.pasteDelivery =
      [[SSPasteboardDelivery alloc] initWithBoard:NSPasteboard.generalPasteboard
                                    restoreFailed:^{
                                      if (owner.terminating)
                                        owner.restoreFailedDuringQuit = YES;
                                      nativeNotice("無法還原先前的剪貼簿");
                                    }];
  self.indicator =
      [[SSWorkIndicator alloc] initWithFailureHandler:^(NSString *message) {
        [owner.panel showStatus:message ?: owner.state];
        owner.item.button.toolTip = message ?: owner.state;
      }];
  for (NSString *name in @[
         AVCaptureDeviceWasConnectedNotification,
         AVCaptureDeviceWasDisconnectedNotification
       ]) {
    [NSNotificationCenter.defaultCenter
        addObserver:self
           selector:@selector(audioDevicesChanged:)
               name:name
             object:nil];
  }
  [NSWorkspace.sharedWorkspace.notificationCenter
      addObserver:self selector:@selector(frontChanged:)
             name:NSWorkspaceDidActivateApplicationNotification object:nil];
  NSRunningApplication *front = NSWorkspace.sharedWorkspace.frontmostApplication;
  prepareComposer(front, NO);
  if ([option(@"show_controls_on_launch") isEqual:@"true"])
    [self showControls:nil];
}
- (void)frontChanged:(NSNotification *)note {
  self.activationCount++;
  NSRunningApplication *app = note.userInfo[NSWorkspaceApplicationKey];
  prepareComposer(app, NO);
  if (SSWebEditorApp(app.bundleIdentifier)) {
    // A newly launched Electron process can activate before its web view exists.
    NSUInteger activation = self.activationCount;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 350 * NSEC_PER_MSEC),
                   dispatch_get_main_queue(), ^{
      if (self.activationCount == activation && !self.busy)
        prepareComposer(app, NO);
    });
  }
}
- (NSString *)shortcutInstructions {
  if (self.shortcutsLent)
    return @"另一個候選正在使用快捷鍵，結束該候選後會恢復。";
  NSString *name =
      [SSGlobalShortcut nameForTrigger:self.recordingShortcut.activeTrigger];
  if (!name)
    return @"點擊麥克風開始錄音";
  return [NSString
      stringWithFormat:@"點擊麥克風或按 %@ 開始錄音",
                       name];
}
- (void)shortcutState:(NSString *)error {
  self.state = error ?: (self.shortcutEnabled ? @"就緒" : @"錄音快捷鍵已停用");
  [self.panel showStatus:self.state];
  self.settings.notice.stringValue = self.state;
  self.panel.shortcutHint.stringValue = [self shortcutInstructions];
  self.settings.shortcutSwitch.state = self.shortcutEnabled;
  for (NSMenuItem *item in self.settings.shortcutPicker.itemArray) {
    if ([item.representedObject isEqual:self.preferredTrigger]) {
      [self.settings.shortcutPicker selectItem:item];
      break;
    }
  }
}
- (void)reloadShortcut {
  if (self.shortcutsLent)
    return;
  int enabled = 0;
  char *stored = goRecordingShortcut(&enabled);
  if (!stored) {
    [self shortcutState:@"錄音快捷鍵設定讀取失敗"];
    return;
  }
  self.preferredTrigger = str(stored);
  free(stored);
  self.shortcutEnabled = enabled != 0;
  NSString *error =
      enabled && !self.keyboardReady
          ? @"系統快捷鍵服務無法啟動"
          : [self.recordingShortcut applyTrigger:self.preferredTrigger
                                         enabled:self.shortcutEnabled
                                            save:nil];
  [self shortcutState:error];
}
- (void)changeShortcut:(NSString *)trigger enabled:(BOOL)enabled {
  if (self.shortcutsLent) {
    nativeNotice("請先結束另一個候選再變更快捷鍵");
    return;
  }
  if (self.busy) {
    nativeNotice("工作結束後可變更錄音快捷鍵");
    return;
  }
  if (!trigger) {
    [self reloadShortcut];
    return;
  }
  if (enabled && !self.keyboardReady) {
    [self shortcutState:@"系統快捷鍵服務無法啟動"];
    return;
  }
  NSString *error = [self.recordingShortcut
      applyTrigger:trigger
           enabled:enabled
              save:^BOOL {
                if (!goSaveRecordingShortcut((char *)trigger.UTF8String,
                                             enabled))
                  return NO;
                self.shortcutEnabled = enabled;
                self.preferredTrigger = trigger;
                return YES;
              }];
  [self shortcutState:error];
}
- (void)toggleShortcutEnabled:(id)sender {
  [self changeShortcut:self.preferredTrigger enabled:!self.shortcutEnabled];
}
- (void)trigger:(NSMenuItem *)item {
  [self changeShortcut:item.representedObject enabled:self.shortcutEnabled];
}
- (void)pickTrigger:(NSPopUpButton *)picker {
  [self trigger:picker.selectedItem];
}
- (void)refreshCopySettings {
  self.settings.resultCopySettings.title =
      self.resultCopyIssue ? @"複製快捷鍵異常…" : @"複製快捷鍵…";
  self.settings.resultCopySettings.toolTip =
      self.resultCopyIssue ?: (self.resultCopyEnabled ? self.resultCopyKey : @"複製快捷鍵已停用");
}
- (void)reloadCopyShortcut {
  if (self.shortcutsLent)
    return;
  int enabled = 0;
  char *key = goCopyShortcut(&enabled);
  if (!key) {
    self.resultCopyIssue = @"複製快捷鍵設定讀取失敗";
  } else {
    self.resultCopyKey = str(key);
    free(key);
    self.resultCopyEnabled = enabled;
    self.resultCopyIssue = enabled && !self.keyboardReady
                         ? @"系統快捷鍵服務無法啟動"
                         : [self.resultCopyShortcut applyTrigger:self.resultCopyKey
                                                   enabled:enabled
                                                      save:nil];
  }
  [self refreshCopySettings];
}
- (void)keyboardLayoutChanged:(NSNotification *)note {
  [self reloadCopyShortcut];
}
- (void)configureCopy:(id)sender {
  NSAlert *alert = [NSAlert new];
  alert.messageText = @"複製本次結果的快捷鍵";
  alert.informativeText =
      self.resultCopyIssue ?: @"預設關閉。可指定 F9 等未使用的按鍵。⌘C 和 ⇧⌘C 保留給前景應用程式。";
  [alert addButtonWithTitle:@"儲存"];
  [alert addButtonWithTitle:@"取消"];
  NSButton *enabled = [NSButton checkboxWithTitle:@"啟用全域複製快捷鍵"
                                           target:nil
                                           action:nil];
  enabled.state = self.resultCopyEnabled;
  NSTextField *key = [NSTextField textFieldWithString:self.resultCopyKey ?: @""];
  [key setAccessibilityLabel:@"複製快捷鍵組合"];
  NSView *form = [[NSView alloc] initWithFrame:NSMakeRect(0, 0, 310, 62)];
  enabled.frame = NSMakeRect(0, 35, 300, 25);
  key.frame = NSMakeRect(0, 3, 310, 25);
  [form addSubview:key];
  [form addSubview:enabled];
  alert.accessoryView = form;
  [alert
      beginSheetModalForWindow:self.settingsWindow
             completionHandler:^(NSModalResponse choice) {
               if (self.shortcutsLent || choice != NSAlertFirstButtonReturn)
                 return;
               NSString *next = [key.stringValue
                   stringByTrimmingCharactersInSet:
                       NSCharacterSet.whitespaceAndNewlineCharacterSet];
               BOOL on = enabled.state == NSControlStateValueOn;
               self.resultCopyIssue =
                   on && !self.keyboardReady
                       ? @"系統快捷鍵服務無法啟動"
                       : [self.resultCopyShortcut
                             applyTrigger:next
                                  enabled:on
                                     save:^BOOL {
                                       if (!goSaveCopyShortcut(
                                               (char *)next.UTF8String, on))
                                         return NO;
                                       self.resultCopyKey = next;
                                       self.resultCopyEnabled = on;
                                       return YES;
                                     }];
               [self refreshCopySettings];
               nativeNotice((char *)(self.resultCopyIssue ?: @"複製快捷鍵設定已儲存")
                                .UTF8String);
             }];
}
- (NSString *)sessionText {
  size_t length = 0;
  char *p = goSessionText(&length);
  NSString *value = [[NSString alloc] initWithBytes:p
                                             length:length
                                           encoding:NSUTF8StringEncoding];
  free(p);
  return value;
}
- (void)refreshResult {
  size_t length = 0;
  int provisional = 0;
  char *bytes = goSessionDisplay(&length, &provisional);
  NSString *value = [[NSString alloc] initWithBytes:bytes
                                             length:length
                                           encoding:NSUTF8StringEncoding]
                        ?: @"";
  free(bytes);
  [self.panel showResult:value provisional:provisional != 0];
}
- (void)pasteResult:(id)sender {
  if (self.busy || self.repasting || self.pasteDelivery.pending || !goCanOpenProfile()) {
    nativeNotice("請等目前工作完成後再貼上");
    return;
  }
  NSString *text = [self sessionText];
  if (!text.length) {
    nativeNotice("目前沒有可貼上的辨識結果");
    return;
  }
  SSStopCorrection();
  self.repasting = YES;
  NSRunningApplication *app = NSWorkspace.sharedWorkspace.frontmostApplication;
  NSUInteger activation = self.activationCount;
  pid_t pid = app.processIdentifier;
  id window = focusedWindow(pid);
  BOOL secure = IsSecureEventInputEnabled();
  prepareComposer(app, YES);
  SSOutputDone done = ^(NSString *issue) {
    self.repasting = NO;
    nativeNotice((char *)(issue ?: @"已重新貼上本次結果").UTF8String);
  };
  BOOL (^current)(void) = ^BOOL {
    return !self.terminating && goCanOpenProfile() && self.activationCount == activation &&
           !app.terminated && NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier == pid &&
           (!window || [window isEqual:focusedWindow(pid)]);
  };
  __block BOOL unpublished = window != nil;
  id (^probe)(void) = ^id {
    BOOL empty = NO;
    id field = focused(app, nil, &empty);
    unpublished = unpublished && empty && !IsSecureEventInputEnabled();
    return field;
  };
  void (^deliver)(id) = ^(id field) {
    if (secure) {
      done(@"安全輸入已啟用，已略過貼上");
      return;
    }
    if ((!field && !(unpublished && window)) || !current()) {
      done(@"請先選取要貼上的欄位");
      return;
    }
    insertText(0, text, field, window, done);
  };
  id field = probe();
  if (!field && window && SSWebEditorApp(app.bundleIdentifier))
    SSRetryComposerFocus(current, probe, deliver);
  else
    deliver(field);
}
- (void)copyResult:(id)sender {
  NSString *issue = [self.pasteDelivery copyResult:[self sessionText]];
  nativeNotice((char *)(issue ?: @"已複製本次辨識結果").UTF8String);
}
- (void)windowWillClose:(NSNotification *)notification {
  if (notification.object == self.settingsWindow) {
    self.settingsWindow.delegate = nil;
    self.settingsWindow = nil;
    self.settings = nil;
    return;
  }
  if (notification.object != self.controls)
    return;
  // Do not keep the whole view hierarchy or a second copy of the transcript
  // alive while dictating from the menu bar. The session stays in Go.
  self.lastControlFrame = self.controls.frame;
  self.controls.delegate = nil;
  self.controls.contentView = nil;
  self.controls = nil;
  self.panel = nil;
}
- (void)showControls:(id)sender {
  if (!self.controls) {
    self.panel = [[SSControlsView alloc] initWithTarget:self];
    self.controls = [[SSRecordPanel alloc]
        initWithContentRect:self.panel.bounds
                  styleMask:NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel | NSWindowStyleMaskMiniaturizable
                    backing:NSBackingStoreBuffered
                      defer:NO];
    self.controls.opaque = NO;
    self.controls.backgroundColor = NSColor.clearColor;
    self.controls.hasShadow = YES;
    self.controls.movableByWindowBackground = YES;
    self.controls.hidesOnDeactivate = NO;
    ((NSPanel *)self.controls).becomesKeyOnlyIfNeeded = YES;
    self.controls.title = @"SpeakSlow 3 · 語音輸入";
    self.controls.releasedWhenClosed = NO;
    self.controls.delegate = self;
    self.controls.contentView = self.panel;
    self.panel.cancelButton.hidden = !self.busy;
    [self.panel updateRecording:self.busy && goActive(self.generation)];
    self.panel.fileResultsButton.hidden = self.busy || !goFileCount();
    [self.panel showStatus:self.state];
    self.panel.shortcutHint.stringValue = [self shortcutInstructions];
    if (NSIsEmptyRect(self.lastControlFrame))
      [self.controls center];
    else
      [self.controls setFrame:[self.controls constrainFrameRect:self.lastControlFrame
                                                       toScreen:nil] display:NO];
  }
  [self applyWindowOptions];
  [self refreshResult];
  [self refreshUsage];
  [self.controls orderFrontRegardless];
}
- (void)refreshUsage {
  if (!self.panel) return;
  __weak SSControlsView *panel = self.panel;
  dispatch_async(dispatch_get_global_queue(QOS_CLASS_UTILITY,0), ^{
    long long count = 0, characters = 0;
    if (!goUsageCounts(&count, &characters)) {
      nativeNotice("無法讀取使用統計");
      return;
    }
    dispatch_async(dispatch_get_main_queue(), ^{
      [panel showStats:count characters:characters];
    });
  });
}
- (void)togglePin:(id)sender {
  setOption(@"window_always_on_top",self.controls.level == NSFloatingWindowLevel ? @"false" : @"true");
  [self applyWindowOptions];
  [self refreshPreferences];
}
- (void)closePanel:(id)sender {
  if ([self windowShouldClose:self.controls]) [self.controls close];
}
- (void)minimizePanel:(id)sender {
  if ([option(@"minimize_to_tray") isEqual:@"true"]) [self.controls close];
  else [self.controls miniaturize:nil];
}
- (void)closeSettings:(id)sender {
  [self.settingsWindow close];
}
- (void)applyWindowOptions {
  if (!self.controls) return;
  self.controls.level = [option(@"window_always_on_top") isEqual:@"true"] ?
      NSFloatingWindowLevel : NSNormalWindowLevel;
  BOOL pinned = self.controls.level == NSFloatingWindowLevel;
  self.panel.pinButton.image = [NSImage imageWithSystemSymbolName:pinned ? @"pin.fill" : @"pin" accessibilityDescription:nil];
  self.panel.pinButton.contentTintColor = pinned ? NSColor.systemBlueColor : NSColor.secondaryLabelColor;
  self.panel.pinButton.toolTip = pinned ? @"取消置頂" : @"視窗置頂";
  self.controls.alphaValue = MAX(.3, MIN(1, option(@"window_opacity").doubleValue));
}
- (BOOL)windowShouldClose:(NSWindow *)window {
  if (window == self.controls && !self.terminating &&
      [option(@"close_to_tray") isEqual:@"false"]) {
    [NSApp terminate:nil];
    return NO;
  }
  return YES;
}
- (void)windowDidMiniaturize:(NSNotification *)note {
  if (note.object == self.controls && [option(@"minimize_to_tray") isEqual:@"true"])
    [self.controls close];
}
- (void)showSettings:(id)sender {
  if (!self.settingsWindow) {
    self.settings = [[SSSettingsView alloc] initWithTarget:self];
    self.settingsWindow = [[SSPreferencesWindow alloc] initWithContentRect:self.settings.bounds
        styleMask:NSWindowStyleMaskBorderless
        backing:NSBackingStoreBuffered defer:NO];
    self.settingsWindow.opaque = NO;
    self.settingsWindow.backgroundColor = NSColor.clearColor;
    self.settingsWindow.hasShadow = YES;
    self.settingsWindow.movableByWindowBackground = YES;
    self.settingsWindow.title = @"SpeakSlow 3 · 設定";
    self.settingsWindow.releasedWhenClosed = NO;
    self.settingsWindow.delegate = self;
    self.settingsWindow.contentView = self.settings;
    [self.settingsWindow center];
    [self refreshCopySettings];
    self.settings.shortcutSwitch.state = self.shortcutEnabled;
    self.settings.shortcutSwitch.enabled = self.settings.shortcutPicker.enabled =
        !self.busy && !self.shortcutsLent;
    self.settings.resultCopySettings.enabled = !self.shortcutsLent;
    NSPopUpButton *picker = self.settings.shortcutPicker;
    for (NSArray *row in [SSGlobalShortcut choices]) {
      [picker addItemWithTitle:row[1]];
      picker.lastItem.representedObject = row[0];
      if ([self.preferredTrigger isEqual:row[0]])
        [picker selectItem:picker.lastItem];
    }
  }
  [self refresh:nil];
  [self.settingsWindow makeKeyAndOrderFront:nil];
  [NSApp activate];
}
- (void)refreshPreferences {
  if (!self.settings) return;
  for (NSString *key in self.settings.switches) {
    NSString *value = option(key);
    self.settings.switches[key].enabled = value.length > 0;
    self.settings.switches[key].state = [value isEqual:@"true"];
    if (!value.length) self.settings.notice.stringValue = @"設定讀取失敗";
  }
  NSString *profile = option(@"apple_response_profile");
  [self.settings.mode selectItemAtIndex:[self.settings.mode indexOfItemWithRepresentedObject:profile]];
  self.settings.opacity.integerValue = lround(100 * option(@"window_opacity").doubleValue);
  self.settings.opacityLabel.stringValue = [NSString stringWithFormat:@"%ld%%", (long)self.settings.opacity.integerValue];
}
- (void)selectMode:(NSPopUpButton *)picker {
  setOption(@"apple_response_profile", picker.selectedItem.representedObject);
  [self refreshPreferences];
}
- (void)changeOpacity:(NSSlider *)slider {
  setOption(@"window_opacity", [@(slider.integerValue / 100.0) stringValue]);
  [self applyWindowOptions];
  [self refreshPreferences];
}
- (void)changeSetting:(NSButton *)button {
  NSString *key = button.identifier;
  if ([key isEqual:@"enable_ai_optimization"] && [option(@"ai_provider") isEqual:@"ollama"]) {
    if (!self.writing) self.writing = [SSWritingWindow new];
    [self.writing showOllama:button.state ? @"enable" : @"disable" model:option(@"ai_model")];
  } else {
    setOption(key, button.state ? @"true" : @"false");
  }
  [self refreshPreferences];
  [self applyWindowOptions];
}
- (void)windowDidBecomeKey:(NSNotification *)note {
  if (note.object == self.settingsWindow) [self refresh:nil];
}
- (void)microphonePermission:(id)sender {
  if ([AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeAudio] ==
      AVAuthorizationStatusNotDetermined) {
    [AVCaptureDevice requestAccessForMediaType:AVMediaTypeAudio
                             completionHandler:^(BOOL granted) {
                               dispatch_async(dispatch_get_main_queue(), ^{
                                 [self refresh:nil];
                               });
                             }];
  } else {
    [NSWorkspace.sharedWorkspace
        openURL:[NSURL
                    URLWithString:@"x-apple.systempreferences:com.apple."
                                  @"preference.security?Privacy_Microphone"]];
  }
}
- (void)accessibilityPermission:(id)sender {
  AXIsProcessTrustedWithOptions(
      (__bridge CFDictionaryRef)
          @{(__bridge NSString *)kAXTrustedCheckOptionPrompt : @YES});
  [self refresh:nil];
}
- (void)audioDevicesChanged:(NSNotification *)note {
  if (![note.object hasMediaType:AVMediaTypeAudio])
    return;
  dispatch_async(dispatch_get_main_queue(), ^{
    [self refreshMicrophones];
  });
}
- (void)applicationDidBecomeActive:(NSNotification *)note {
  if (!self.busy && self.shortcutEnabled &&
      !self.recordingShortcut.activeTrigger)
    [self reloadShortcut];
  if (self.settings)
    [self refresh:nil];
}
- (void)fillMicrophones:(NSMenu *)menu popup:(BOOL)popup {
  [menu removeAllItems];
  int legacy = 0;
  char *stored = goMicrophonePreference(&legacy);
  if (!stored) {
    [menu addItemWithTitle:@"麥克風設定讀取失敗" action:NULL keyEquivalent:@""]
        .enabled = NO;
    if (popup)
      self.settings.micNote.stringValue = @"請重新檢查裝置設定";
    return;
  }
  NSString *saved = str(stored);
  free(stored);
  BOOL authorized =
      [AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeAudio] ==
      AVAuthorizationStatusAuthorized;
  SEL action = popup ? NULL : @selector(device:);
  [self add:@"系統預設" action:action value:@"" menu:menu];
  NSMenuItem *selected = menu.itemArray.lastObject;
  BOOL found = NO;
  for (AVCaptureDevice *device in authorized ? devices() : @[]) {
    [self add:device.localizedName
        action:action
         value:device.uniqueID
          menu:menu];
    if ([device.uniqueID isEqual:saved]) {
      selected = menu.itemArray.lastObject;
      found = YES;
    }
  }
  NSString *note = @"";
  if (legacy || (saved.length && !found)) {
    NSString *label =
        legacy ? @"原 2.x 麥克風（需重新選取）"
               : (authorized ? @"先前的麥克風（未連接）" : @"先前選取的麥克風");
    [self add:label action:NULL value:nil menu:menu];
    selected = menu.itemArray.lastObject;
    if (legacy)
      note = @"2.x 的裝置需重新選取，目前採用系統預設。";
    else if (authorized)
      note = @"指定裝置未連接，本次錄音將嘗試系統預設。";
  }
  if (popup) {
    [self.settings.micPicker selectItem:selected];
    // Keep the original choice as a visible placeholder, even without
    // permission.
    if (!selected.representedObject)
      selected.enabled = NO;
    self.settings.micNote.stringValue = self.captureDescription ?: note;
    self.settings.micNote.toolTip = self.captureDescription ?: note;
  } else
    selected.state = NSControlStateValueOn;
}
- (void)refreshMicrophones {
  if (self.settings.micPicker)
    [self fillMicrophones:self.settings.micPicker.menu popup:YES];
}
- (void)pickedMicrophone:(NSPopUpButton *)picker {
  NSMenuItem *item = picker.selectedItem;
  if (item.representedObject)
    [self device:item];
}
- (void)refreshOutput {
  NSInteger flags = goOutputFlags();
  self.settings.pasteSwitch.enabled = self.settings.enterSwitch.enabled = flags >= 0;
  self.settings.pasteSwitch.state = flags >= 0 && (flags & SSOutputPaste);
  self.settings.enterSwitch.state = flags >= 0 && (flags & SSOutputReturn);
  if (flags < 0)
    nativeNotice("無法讀取輸入設定");
}
- (void)outputChanged:(NSButton *)button {
  setOption(button == self.settings.pasteSwitch ? @"paste_after_transcription"
                                       : @"auto_enter_after_paste",
            button.state ? @"true" : @"false");
  [self refreshOutput];
}
- (void)refresh:(id)sender {
  [self refreshPreferences];
  [self refreshOutput];
  if (sender && !self.busy) {
    [self reloadShortcut];
    [self reloadCopyShortcut];
  }
  [self refreshMicrophones];
  NSString *mic = @"待詢問";
  switch ([AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeAudio]) {
  case AVAuthorizationStatusAuthorized:
    mic = @"已允許";
    break;
  case AVAuthorizationStatusDenied:
    mic = @"未允許";
    break;
  case AVAuthorizationStatusRestricted:
    mic = @"受限制";
    break;
  default:
    break;
  }
  [self.settings showMicrophoneAccess:mic accessibility:AXIsProcessTrusted()];
}
- (BOOL)applicationShouldHandleReopen:(NSApplication *)app
                    hasVisibleWindows:(BOOL)flag {
  [self showControls:nil];
  return YES;
}
- (void)add:(NSString *)title
     action:(SEL)action
      value:(id)value
       menu:(NSMenu *)menu {
  NSMenuItem *i = [menu addItemWithTitle:title action:action keyEquivalent:@""];
  i.target = self;
  i.representedObject = value;
}
- (void)showSubtitles:(id)sender {
  if (!self.subtitles)
    self.subtitles = [SSSubtitleWindow new];
  [self.subtitles show];
}
- (void)showImporter:(id)sender {
  if (!self.importer)
    self.importer = [SSImportWindow new];
  [self.importer
      showSnapshot:[sender isKindOfClass:NSString.class] ? sender : nil];
}
- (void)showWriting:(id)sender {
  if (!self.writing) self.writing=[SSWritingWindow new];
  [self.writing show];
}
- (void)provider:(id)sender {
  NSAlert *alert = [NSAlert new];
  alert.messageText = @"潤稿服務";
  alert.informativeText =
      @"Apple 與 Ollama 使用本機服務。啟用遠端服務後，辨識文字會傳到指定網址。";
  [alert addButtonWithTitle:@"儲存"];
  [alert addButtonWithTitle:@"取消"];
  NSView *form = [[NSView alloc] initWithFrame:NSMakeRect(0, 0, 400, 180)];
  NSPopUpButton *providers = [[NSPopUpButton alloc] initWithFrame:NSZeroRect
                                                        pullsDown:NO];
  NSArray *choices = @[
    @"apple_on_device", @"ollama", @"openai", @"deepseek", @"gemini", @"custom"
  ];
  [providers addItemsWithTitles:choices];
  [providers selectItemWithTitle:option(@"ai_provider")];
  NSPopUpButton *modes = [[NSPopUpButton alloc] initWithFrame:NSZeroRect
                                                    pullsDown:NO];
  [modes
      addItemsWithTitles:@[ @"先輸入原文，再保存本機潤稿", @"等待潤稿後輸入" ]];
  [modes
      selectItemAtIndex:[option(@"apple_polishing_output_mode") isEqual:@"fast"]
                            ? 0
                            : 1];
  NSTextField *base = [NSTextField textFieldWithString:option(@"ai_base_url")];
  NSTextField *model = [NSTextField textFieldWithString:option(@"ai_model")];
  NSSecureTextField *key = [[NSSecureTextField alloc] initWithFrame:NSZeroRect];
  key.placeholderString = @"留白沿用相同網址的已存金鑰";
  NSArray *inputs = @[ providers, modes, base, model, key ];
  NSArray *labels =
      @[ @"服務", @"Apple 輸出", @"遠端網址", @"模型名稱", @"API 金鑰" ];
  for (int i = 0; i < 5; i++) {
    NSView *input = inputs[i];
    input.frame = NSMakeRect(94, 145 - i * 33, 300, 28);
    [form addSubview:input];
    NSTextField *label = [NSTextField labelWithString:labels[i]];
    label.frame = NSMakeRect(0, 145 - i * 33, 90, 24);
    [form addSubview:label];
  }
  alert.accessoryView = form;
  [NSApp activate];
  if ([alert runModal] != NSAlertFirstButtonReturn)
    return;
  if ([providers.titleOfSelectedItem isEqual:@"ollama"]) {
    if (!self.writing) self.writing=[SSWritingWindow new];
    [self.writing showOllama:model.stringValue.length?@"use":@"refresh" model:model.stringValue];
    return;
  }
  int result = goConfigureProvider(
      (char *)providers.titleOfSelectedItem.UTF8String,
      (char *)base.stringValue.UTF8String, (char *)model.stringValue.UTF8String,
      (char *)key.stringValue.UTF8String,
      modes.indexOfSelectedItem == 0 ? "fast" : "wait_for_polished");
  if (result == 2)
    nativeNotice("更換遠端網址時請輸入該服務的金鑰");
  else if (!result)
    nativeNotice("潤稿設定無法儲存，請檢查網址與模型");
}
- (void)chooseTerm:(id)sender {
  NSDictionary *d = self.terms.selectedItem.representedObject;
  self.from.stringValue = d[@"original"] ?: @"";
  self.to.stringValue = d[@"replacement"] ?: @"";
}
- (void)dictionary:(id)sender {
  if (!self.writing) self.writing = [SSWritingWindow new];
  [self.writing showDictionary];
}
- (void)emojiAliases:(id)sender {
  char *json = goEmojiAliases();
  if (!json) {
    nativeNotice("語音符號讀取失敗");
    return;
  }
  NSData *data = [NSData dataWithBytes:json length:strlen(json)];
  free(json);
  NSDictionary *aliases = [NSJSONSerialization JSONObjectWithData:data
                                                          options:0
                                                            error:nil];
  if (![aliases isKindOfClass:NSDictionary.class]) {
    nativeNotice("語音符號讀取失敗");
    return;
  }
  NSMutableArray *items = [NSMutableArray array];
  for (NSString *name in
       [aliases.allKeys sortedArrayUsingSelector:@selector(compare:)]) {
    [items addObject:@{@"original" : name, @"replacement" : aliases[name]}];
  }
  [self editEmojiItems:items];
}
- (void)editEmojiItems:(NSArray *)items {
  NSAlert *alert = [NSAlert new];
  alert.messageText = @"自訂語音符號";
    alert.informativeText =
        @"說出名稱後加上「表情」或「符號」，即可輸入對應文字。";
  [alert addButtonWithTitle:@"儲存"];
  [alert addButtonWithTitle:@"取消"];
  [alert addButtonWithTitle:@"刪除選取項目"];
  NSView *form = [[NSView alloc] initWithFrame:NSMakeRect(0, 0, 350, 160)];
  self.terms = [[NSPopUpButton alloc] initWithFrame:NSMakeRect(0, 125, 350, 28)
                                          pullsDown:NO];
  [self.terms addItemWithTitle:@"新增項目"];
  for (NSDictionary *d in items) {
    [self.terms.menu addItemWithTitle:d[@"original"]
                               action:NULL
                        keyEquivalent:@""];
    self.terms.lastItem.representedObject = d;
  }
  self.terms.target = self;
  self.terms.action = @selector(chooseTerm:);
  [form addSubview:self.terms];
  self.from = [NSTextField textFieldWithString:@""];
  self.to = [NSTextField textFieldWithString:@""];
  NSArray *inputs = @[ self.from, self.to ];
  NSArray *labels =
      @[ @"名稱", @"符號" ];
  for (NSUInteger i = 0; i < labels.count; i++) {
    NSTextField *field = inputs[i];
    field.frame = NSMakeRect(85, 95 - i * 30, 260, 24);
    NSTextField *label = [NSTextField labelWithString:labels[i]];
    label.frame = NSMakeRect(0, 95 - i * 30, 80, 24);
    [form addSubview:label];
    [form addSubview:field];
  }
  [self chooseTerm:nil];
  alert.accessoryView = form;
  [NSApp activate];
  NSModalResponse answer = [alert runModal];
  NSString *old =
      self.terms.selectedItem.representedObject[@"original"] ?: @"";
  BOOL remove = answer == NSAlertThirdButtonReturn;
  if (answer == NSAlertFirstButtonReturn || (remove && old.length)) {
    if (!goEditEmoji((char *)old.UTF8String,
                     (char *)self.from.stringValue.UTF8String,
                     (char *)self.to.stringValue.UTF8String, remove))
      nativeNotice("語音符號未儲存，請確認名稱和符號皆已填寫且名稱未重複");
  }
}
- (void)showFileResults:(id)sender {
  if (!self.fileResults)
    self.fileResults = [SSFileQueueWindow new];
  [self.fileResults refresh];
  [self.fileResults.window makeKeyAndOrderFront:nil];
}
- (void)queueAudioPaths:(NSArray<NSString *> *)paths {
  if (!paths.count)
    return;
  __attribute__((objc_precise_lifetime)) NSMutableData *storage =
      [NSMutableData dataWithLength:paths.count * sizeof(char *)];
  char **names = storage.mutableBytes;
  for (NSUInteger i = 0; i < paths.count; i++)
    names[i] = (char *)paths[i].fileSystemRepresentation;
  goQueueFiles(names, (int)paths.count);
}
- (void)openAudio:(id)sender {
  NSOpenPanel *p = [NSOpenPanel openPanel];
  p.canChooseDirectories = NO;
  p.allowsMultipleSelection = YES;
  [p beginWithCompletionHandler:^(NSModalResponse response) {
    if (response == NSModalResponseOK) {
      NSMutableArray *paths = [NSMutableArray array];
      for (NSURL *u in p.URLs)
        [paths addObject:u.path];
      [self queueAudioPaths:paths];
    }
  }];
}
- (void)application:(NSApplication *)app
          openFiles:(NSArray<NSString *> *)paths {
  NSMutableArray *audio = [NSMutableArray array];
  for (NSString *path in paths) {
    if ([path.pathExtension isEqual:@"snapshot"])
      [self showImporter:path];
    else
      [audio addObject:path];
  }
  [self queueAudioPaths:audio];
  [app replyToOpenOrPrint:NSApplicationDelegateReplySuccess];
}
- (void)toggle:(id)sender {
  if (self.repasting) {
    nativeNotice("正在貼上，請稍後錄音");
    return;
  }
  if (self.shortcutsLent) {
    nativeNotice("請在新開啟的候選開始錄音");
    return;
  }
  NSRunningApplication *front = NSWorkspace.sharedWorkspace.frontmostApplication;
  // Only the original recording target may select app-specific words or style.
  NSString *bundle = self.target && !self.target.terminated && [front isEqual:self.target] ? front.bundleIdentifier : nil;
  long long gen = goToggle((char *)(bundle ?: @"").UTF8String);
  if (gen) {
    SSStopCorrection();
    self.generation = gen;
    self.target = front;
    self.focusFailure = nil;
    self.recordingSecure = IsSecureEventInputEnabled();
    // Electron may have discarded its accessibility tree while remaining
    // foreground. Request it before the first focus read, even after idle.
    NSUInteger activation = self.activationCount;
    prepareComposer(front, NO);
    self.recordingActivation = activation;
    self.recordingBoardChange = NSPasteboard.generalPasteboard.changeCount;
    self.recordingWindow = focusedWindow(front.processIdentifier);
    BOOL unpublished = NO;
    self.focus = focused(front, nil, &unpublished);
    self.recordingUnpublished = unpublished && self.recordingWindow != nil &&
                                [self.recordingWindow isEqual:focusedWindow(front.processIdentifier)];
    if (!self.focus && SSWebEditorApp(front.bundleIdentifier)) {
      // Never resolve a late editor in a different window or after stop.
      pid_t pid = front.processIdentifier;
      id window = self.recordingWindow;
      NSTimeInterval start = NSProcessInfo.processInfo.systemUptime;
      SSRetryComposerFocus(^BOOL {
        return self.generation == gen && self.target == front && !self.focus &&
               self.activationCount == activation && goActive(gen) &&
               NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier ==
                   front.processIdentifier;
      }, ^id {
        BOOL empty = NO;
        id field = focused(front, nil, &empty);
        if (self.generation != gen) return nil;
        if (IsSecureEventInputEnabled()) self.recordingSecure = YES;
        if (!empty || ![window isEqual:focusedWindow(pid)]) self.recordingUnpublished = NO;
        if (!field) return nil;
        // Without an initial window identity retain the original short limit.
        if (!window)
          return NSProcessInfo.processInfo.systemUptime - start <= .15 ? field : nil;
        return [window isEqual:focusedWindow(pid)] ? field : nil;
      }, ^(id field) { if (field) self.focus = field; });
    }
  }
}
- (void)updateEscape {
  BOOL needed = self.keyboardReady && !self.shortcutsLent && !self.terminating &&
                self.busy;
  if (needed && !self.escape) {
    EventHotKeyRef key = NULL;
    if (registerKey(kVK_Escape, 0, 2, &key) == noErr) self.escape = key;
  } else if (!needed && self.escape) {
    UnregisterEventHotKey(self.escape);
    self.escape = NULL;
  }
}
- (void)cancel:(id)sender {
  SSStopCorrection();
  goCancel();
}
- (void)device:(NSMenuItem *)i {
  setOption(@"v3_microphone_uid", i.representedObject);
  [self refreshMicrophones];
}
- (void)history:(id)sender {
  if (!self.history)
    self.history = [[SSHistoryWindow alloc] init];
  [self.history openHistoryBusy:self.busy];
}
- (void)retry:(id)sender {
  goRetry();
}
- (void)probeAssets:(id)sender {
  goSpeechAssets(0);
}
- (void)installAssets:(id)sender {
  goSpeechAssets(1);
}
- (NSApplicationTerminateReply)applicationShouldTerminate:
    (NSApplication *)sender {
  self.terminating = YES;
  [self updateEscape];
  SSStopCorrection();
  BOOL pending = goBeginShutdown() != 0;
  [self stop:self.generation];
  if (pending)
    return NSTerminateLater;
  if (self.pasteDelivery.pending) {
    [self finishQuit:YES];
    return NSTerminateLater;
  }
  return NSTerminateNow;
}
- (void)finishQuit:(BOOL)workerReady {
  [self.pasteDelivery whenSettled:^(BOOL restored) {
    BOOL clipOK = restored && !self.restoreFailedDuringQuit;
    BOOL allow = workerReady && clipOK;
    [NSApp replyToApplicationShouldTerminate:allow];
    if (!allow) {
      self.terminating = NO;
      [self updateEscape];
      self.restoreFailedDuringQuit = NO;
      if (!workerReady && !clipOK)
        nativeNotice("結束中止：錄音寫入與剪貼簿還原均失敗");
      else
        nativeNotice(clipOK ? "結束中止：錄音寫入失敗，已保留暫存檔"
                            : "結束中止：無法還原先前的剪貼簿");
      goResumeAfterQuitFailure();
    }
  }];
}
- (void)quit:(id)sender {
  [NSApp terminate:nil];
}
- (void)begin:(long long)gen uid:(NSString *)uid legacy:(BOOL)legacy {
  if (!goActive(gen))
    return;
  AVAuthorizationStatus auth =
      [AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeAudio];
  if (auth == AVAuthorizationStatusNotDetermined) {
    [AVCaptureDevice requestAccessForMediaType:AVMediaTypeAudio
                             completionHandler:^(BOOL granted) {
                               dispatch_async(dispatch_get_main_queue(), ^{
                                 if (granted)
                                   [self begin:gen uid:uid legacy:legacy];
                                 else
                                   goFail(gen, "microphone_denied");
                               });
                             }];
    return;
  }
  if (auth != AVAuthorizationStatusAuthorized) {
    goFail(gen, "microphone_denied");
    return;
  }
  AVCaptureSession *s = [AVCaptureSession new];
  AVCaptureAudioDataOutput *out = [AVCaptureAudioDataOutput new];
  __block AVCaptureDeviceInput *input = nil;
  BOOL fallback = NO;
  BOOL available = SSPrepareMicrophone(
      uid,
      ^BOOL(NSString *chosen) {
        AVCaptureDevice *device =
            chosen.length
                ? [AVCaptureDevice deviceWithUniqueID:chosen]
                : [AVCaptureDevice defaultDeviceWithMediaType:AVMediaTypeAudio];
        if (!device || !device.connected ||
            ![device hasMediaType:AVMediaTypeAudio])
          return NO;
        input = [AVCaptureDeviceInput deviceInputWithDevice:device error:nil];
        return input != nil && [s canAddInput:input];
      },
      &fallback);
  if (!available) {
    goFail(gen, "microphone_unavailable");
    return;
  }
  [s addInput:input];
  if (![s canAddOutput:out]) {
    goFail(gen, "microphone_unavailable");
    return;
  }
  [s addOutput:out];
  out.audioSettings = @{
    AVFormatIDKey : @(kAudioFormatLinearPCM),
    AVSampleRateKey : @16000,
    AVNumberOfChannelsKey : @1,
    AVLinearPCMBitDepthKey : @16,
    AVLinearPCMIsFloatKey : @NO,
    AVLinearPCMIsBigEndianKey : @NO
  };
  self.capture = [[Capture alloc] init];
  self.capture.job = gen;
  [out setSampleBufferDelegate:self.capture queue:self.samples];
  self.session = s;
  NSNotificationCenter *center = NSNotificationCenter.defaultCenter;
  void (^fault)(NSNotification *) = ^(NSNotification *note) {
    // A queued notification from a released device must not cancel a later job.
    dispatch_async(dispatch_get_main_queue(), ^{
      if (self.session == s && self.generation == gen)
        goFail(gen, "microphone_interrupted");
    });
  };
  NSMutableArray *observers = [NSMutableArray array];
  for (NSString *name in @[
         AVCaptureSessionRuntimeErrorNotification,
         AVCaptureSessionWasInterruptedNotification
       ]) {
    [observers addObject:[center addObserverForName:name
                                             object:s
                                              queue:nil
                                         usingBlock:fault]];
  }
  [observers addObject:[center addObserverForName:
                                   AVCaptureDeviceWasDisconnectedNotification
                                           object:input.device
                                            queue:nil
                                       usingBlock:fault]];
  self.captureObservers = observers;
  [s startRunning];
  if (!s.running) {
    goFail(gen, "microphone_unavailable");
    return;
  }
  self.captureDescription =
      [NSString stringWithFormat:@"本次使用 %@。變更輸入裝置將於下次錄音生效。",
                                 input.device.localizedName];
  self.settings.micNote.stringValue = self.captureDescription;
  self.settings.micNote.toolTip = self.captureDescription;
  nativeStatus(fallback ? "錄音中 · 改用系統預設"
                        : (legacy ? "錄音中 · 系統預設" : "錄音中"),
               1);
}
- (void)stop:(long long)gen {
  if (gen != self.generation)
    return;
  if (self.session) {
    for (id token in self.captureObservers)
      [NSNotificationCenter.defaultCenter removeObserver:token];
    self.captureObservers = nil;
    [self.session stopRunning];
    dispatch_sync(self.samples, ^{
                  });
    self.capture = nil;
    self.session = nil;
    self.captureDescription = nil;
    [self refreshMicrophones];
  }
  goEnded(gen);
}
@end

void nativeResultChanged(void) {
  dispatch_async(dispatch_get_main_queue(), ^{
    if (desk.controls.visible)
      [desk refreshResult];
  });
}
void nativeRun(void) {
  @autoreleasepool {
    [NSApplication sharedApplication];
    [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
    desk = [[Desktop alloc] init];
    NSApp.delegate = desk;
    [NSApp run];
  }
}
void nativeBegin(long long gen, char *mic, int legacy) {
  NSString *uid = str(mic);
  dispatch_async(dispatch_get_main_queue(), ^{
    [desk begin:gen uid:uid legacy:legacy != 0];
  });
}
void nativeStop(long long gen) {
  dispatch_async(dispatch_get_main_queue(), ^{
    [desk stop:gen];
  });
}
// A settings or history error must not end another active job's indicator
// or unregister its cancel key. Job transitions alone own those controls.
void nativeNotice(char *s) {
  NSString *message = str(s);
  dispatch_async(dispatch_get_main_queue(), ^{
    [desk.panel showStatus:message];
    desk.settings.notice.stringValue = message;
    desk.item.button.toolTip = message;
    if (!desk.busy)
      desk.state = message;
  });
}
static void refreshFileResults(void) {
  if (desk.panel)
    desk.panel.fileResultsButton.hidden = desk.busy || !goFileCount();
  if (desk.fileResults.window.visible)
    [desk.fileResults refresh];
}
void nativeFileQueueChanged(void) {
  dispatch_async(dispatch_get_main_queue(), ^{ refreshFileResults(); });
}
void nativeStatus(char *s, int active) {
  NSString *text = str(s);
  dispatch_async(dispatch_get_main_queue(), ^{
    desk.state = text;
    desk.busy = active;
    refreshFileResults();
    [desk.history jobState:text active:active != 0];
    desk.panel.cancelButton.hidden = !active;
    [desk.panel updateRecording:active && goActive(desk.generation)];
    [desk.panel showStatus:text];
    if (!active && desk.panel) [desk refreshUsage];
    desk.settings.shortcutSwitch.enabled = !active && !desk.shortcutsLent;
    desk.settings.shortcutPicker.enabled = !active && !desk.shortcutsLent;
    desk.item.button.toolTip = text;
    [desk updateEscape];
    if (active) {
      [desk.indicator showStatus:text];
    } else {
      [desk.indicator hide];
    }
  });
}
static BOOL safeTextField(AXUIElementRef field) {
  // Password fields may expose AXTextField with a secure subrole.
  for (NSString *key in @[@"AXSubrole", @"AXProtectedContent", @"AXEnabled", @"AXEditable", @"AXReadOnly"]) {
    CFTypeRef raw = NULL;
    AXError error = AXUIElementCopyAttributeValue(field, (__bridge CFStringRef)key, &raw);
    id value = CFBridgingRelease(raw);
    if (error == kAXErrorNoValue || error == kAXErrorAttributeUnsupported) continue;
    if (error != kAXErrorSuccess) return NO;
    if ([key isEqualToString:@"AXSubrole"]) {
      if (![value isKindOfClass:NSString.class] || [value isEqual:@"AXSecureTextField"]) return NO;
    } else {
      BOOL positive = [key isEqual:@"AXEnabled"] || [key isEqual:@"AXEditable"];
      if (![value isKindOfClass:NSNumber.class] || [value boolValue] != positive) return NO;
    }
  }
  return YES;
}

// Inspect the selection and only the range we just inserted. Reading the
// entire value would expose unrelated contents of the destination document.
static NSRange selectionOf(AXUIElementRef field) {
  CFTypeRef value = NULL;
  AXError err = AXUIElementCopyAttributeValue(
      field, kAXSelectedTextRangeAttribute, &value);
  CFRange range = {0, 0};
  BOOL valid =
      err == kAXErrorSuccess && value &&
      CFGetTypeID(value) == AXValueGetTypeID() &&
      AXValueGetValue((AXValueRef)value, kAXValueCFRangeType, &range) &&
      range.location >= 0 && range.length >= 0;
  if (value)
    CFRelease(value);
  return valid ? NSMakeRange(range.location, range.length)
               : NSMakeRange(NSNotFound, 0);
}
static NSNumber *editorCharacterCount(AXUIElementRef field) {
  CFTypeRef raw = NULL;
  AXError error = AXUIElementCopyAttributeValue(field, kAXNumberOfCharactersAttribute, &raw);
  id count = CFBridgingRelease(raw);
  if (error != kAXErrorSuccess || ![count isKindOfClass:NSNumber.class] ||
      CFGetTypeID((__bridge CFTypeRef)count) != CFNumberGetTypeID() || [count integerValue] < 0)
    return nil;
  return count;
}

// Zen may omit AXSelectedTextRange on an empty bar or a selected URL.
// Require a focused writable text editor, not just an expandable combo box.
static BOOL editableCombo(AXUIElementRef field, NSString *bundle, NSRange *selection) {
  if (selection->location != NSNotFound) return YES;
  if (![bundle isEqual:@"app.zen-browser.zen"]) return NO;
  Boolean writable = false;
  if (AXUIElementIsAttributeSettable(field, kAXValueAttribute, &writable) != kAXErrorSuccess ||
      !writable) return NO;
  CFTypeRef raw = NULL;
  AXError error = AXUIElementCopyAttributeValue(field, kAXFocusedAttribute, &raw);
  id active = CFBridgingRelease(raw);
  if (error != kAXErrorSuccess || ![active isEqual:@YES]) return NO;
  NSNumber *count = editorCharacterCount(field);
  *selection = SSComboSelection(*selection, bundle, count);
  return count != nil;
}

// AX setters can acknowledge an edit that the receiver vetoed. Do not read
// any document text unless the original field's caret first moved to exactly
// the end of the expected insertion. AX calls can yield to the other app.
static SSReceipt fieldReceipt(AXUIElementRef field, NSRange range,
                              NSString *expected, SSOutputCheck target,
                              BOOL awaitingFirstCaret, NSString **issue) {
  *issue = target();
  if (*issue || range.location == NSNotFound)
    return SSReceiptUnknown;
  NSRange caret = selectionOf(field);
  *issue = target();
  if (*issue) return SSReceiptUnknown;
  // An empty Zen bar can publish its first caret after Command-V. Poll
  // only the receipt within the existing time budget, never the write.
  if (caret.location == NSNotFound)
    return awaitingFirstCaret ? SSReceiptPending : SSReceiptUnknown;
  if (!NSEqualRanges(caret, NSMakeRange(NSMaxRange(range), 0)))
    return SSReceiptPending;
  CFRange requested = CFRangeMake(range.location, range.length);
  AXValueRef parameter = AXValueCreate(kAXValueCFRangeType, &requested);
  if (!parameter)
    return SSReceiptUnknown;
  CFTypeRef value = NULL;
  AXError err = AXUIElementCopyParameterizedAttributeValue(
      field, kAXStringForRangeParameterizedAttribute, parameter, &value);
  CFRelease(parameter);
  id string = CFBridgingRelease(value);
  *issue = target();
  if (*issue || err != kAXErrorSuccess || ![string isKindOfClass:NSString.class])
    return SSReceiptUnknown;
  caret = selectionOf(field);
  *issue = target();
  if (*issue || caret.location == NSNotFound)
    return SSReceiptUnknown;
  return SSFieldReceivedText(range, caret, expected, string)
             ? SSReceiptConfirmed : SSReceiptPending;
}

static BOOL postKey(pid_t pid, CGKeyCode key, CGEventFlags flags) {
  CGEventRef down = CGEventCreateKeyboardEvent(NULL, key, true);
  CGEventRef up = CGEventCreateKeyboardEvent(NULL, key, false);
  if (!down || !up) {
    if (down)
      CFRelease(down);
    if (up)
      CFRelease(up);
    return NO;
  }
  CGEventSetFlags(down, flags);
  CGEventSetFlags(up, flags);
  CGEventPostToPid(pid, down);
  CGEventPostToPid(pid, up);
  CFRelease(down);
  CFRelease(up);
  return YES;
}

static BOOL modifiersHeld(void) {
  CGEventFlags mask = kCGEventFlagMaskShift | kCGEventFlagMaskControl |
                      kCGEventFlagMaskAlternate | kCGEventFlagMaskCommand;
  return (CGEventSourceFlagsState(kCGEventSourceStateHIDSystemState) & mask) != 0;
}

// Generation zero is an explicit panel action on the current session result.
// It never participates in recording, correction learning, or auto-Return.
static void insertText(long long gen, NSString *text, id manualField, id manualWindow, SSOutputDone complete) {
  if (!text.length) {
    complete(@"沒有可輸入的文字");
    return;
  }
  BOOL manual = gen == 0;
  NSRunningApplication *app = manual ? NSWorkspace.sharedWorkspace.frontmostApplication : desk.target;
  id original = manual ? manualField : desk.focus;
  pid_t pid = app.processIdentifier;
  NSUInteger activation = desk.activationCount;
  NSUInteger startActivation = manual ? activation : desk.recordingActivation;
  id window = manual ? manualWindow : desk.recordingWindow;
  // A known editor never downgrades to window-only delivery after losing focus.
  BOOL windowOnly = !original && window && (manual || desk.recordingUnpublished);
  __block BOOL clipboardRead = NO, direct = NO;
  __block NSString *boardReason = @"none";
  __block NSString *stage = @"focus", *role = @"unknown";
  __block BOOL posted = NO;
  SSOutputDone finish = ^(NSString *issue) {
    // Fixed metadata only. Never log transcript, field values, window titles or errors.
    os_log(OS_LOG_DEFAULT, "SpeakSlow delivery app=%{public}@ role=%{public}@ method=%{public}@ manual=%d stage=%{public}@ posted=%d confirmed=%d windowOnly=%d read=%d board=%{public}@",
           app.bundleIdentifier ?: @"unknown", role, direct ? @"ax-selection" : @"cmd-v",
           manual, stage, posted, !issue && (posted || direct), windowOnly,
           windowOnly && posted ? (int)clipboardRead : -1, boardReason);
    // Clipboard-only recovery for a switched-away target. Never overwrite a copy
    // made since recording began, retry an insertion, or copy on cancel/secure input.
    NSInteger fallbackFlags = issue && !manual ? goOutputFlags() : 0;
    if (issue && !manual && !posted && !direct && [stage isEqual:@"focus"] &&
        startActivation != activation && goDelivery(gen) && !desk.terminating &&
        !desk.recordingSecure && !IsSecureEventInputEnabled() && text.length &&
        AXIsProcessTrusted() && (fallbackFlags >= 0 && (fallbackFlags & SSOutputPaste)) &&
        [desk.pasteDelivery copyFallback:text ifUnchangedSince:desk.recordingBoardChange]) {
      issue = @"未貼入原欄位；辨識文字已複製，可手動貼上";
    }
    complete(issue);
  };
  SSOutputCheck target = ^NSString * {
    if (desk.terminating || (manual ? !goCanOpenProfile() : !goDelivery(gen)))
      return @"已取消輸入";
    if (!AXIsProcessTrusted())
      return @"歷史已保存，請授權輔助使用以輸入文字";
    if ((!manual && desk.recordingSecure) || IsSecureEventInputEnabled())
      return @"安全輸入已啟用，已略過貼上";
    if (!app || app.terminated || pid <= 0 || (!original && !windowOnly) || pid == getpid())
      return manual ? @"請先選取要貼上的欄位" :
          (desk.focusFailure ?: @"未取得開始錄音時的輸入欄位，文字已保存在歷史");
    if (window && ![window isEqual:focusedWindow(pid)])
      return @"焦點視窗已變更，文字已保存在歷史";
    BOOL unpublished = NO;
    id now = focused(app, original, &unpublished);
    BOOL same = windowOnly ? (unpublished && !now && [window isEqual:focusedWindow(pid)])
                           : (now && [original isEqual:now]);
    if (!SSDeliveryFocusMatches(startActivation, activation, desk.activationCount, original != nil, window != nil, same) || IsSecureEventInputEnabled() ||
        NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier != pid)
      return @"無法確認仍是原輸入欄位，文字已保存在歷史";
    return nil;
  };
  __block NSRange insertedRange = NSMakeRange(NSNotFound, 0);
  __block BOOL awaitingFirstCaret = NO;
  AXUIElementRef field = (__bridge AXUIElementRef)original;
  SSDeliverDictation(
      ^NSInteger {
        NSInteger flags = manual ? SSOutputPaste : goOutputFlags();
        return (windowOnly || direct || startActivation != activation) && flags >= 0 ? flags & ~SSOutputReturn : flags;
      },
      target,
      ^(SSOutputCheck validate, SSOutputDone inserted) {
        stage = @"editor";
        if (windowOnly) {
          role = @"unpublished";
        } else {
          NSString *currentRole = editorRole(original);
          if (!SSTextEditorRole(currentRole)) {
            role = SSFocusContainer(currentRole) ? @"container" : @"unsupported";
            inserted(@"未確認文字輸入欄位，文字已保存在歷史");
            return;
          }
          role = currentRole;
          NSRange initial = [role isEqual:@"AXComboBox"] ? selectionOf(field) : NSMakeRange(NSNotFound, 0);
          if (!safeTextField(field) ||
              ([role isEqual:@"AXComboBox"] && !editableCombo(field, app.bundleIdentifier, &initial))) {
            inserted(@"無法確認欄位可安全輸入，文字已保存在歷史");
            return;
          }
        }
        if (!CGPreflightPostEventAccess()) {
          inserted(@"系統未允許模擬鍵盤輸入，文字已保存在歷史");
          return;
        }
        stage = @"modifiers";
        SSWaitForModifiers(^BOOL { return modifiersHeld(); }, validate, ^(NSString *error) {
          if (error) {
            inserted(error);
            return;
          }
          stage = @"clipboard";
          void (^observe)(BOOL) = nil;
          if (windowOnly) observe = ^(BOOL read) { clipboardRead = read; };
          [desk.pasteDelivery sendText:text validate:validate post:^NSString * {
            stage = @"dispatch";
            if (!windowOnly) {
              NSRange selection = selectionOf(field);
              BOOL missing = selection.location == NSNotFound;
              NSInteger flags = goOutputFlags();
              if (!manual && flags >= 0 && !(flags & SSOutputReturn))
                SSPrepareCorrection(gen, app, original, text);
              if (!safeTextField(field) || ![role isEqual:editorRole(original)] ||
                  ([role isEqual:@"AXComboBox"] && !editableCombo(field, app.bundleIdentifier, &selection)))
                return @"欄位狀態已變更，請檢查後重新貼上";
              awaitingFirstCaret = missing && selection.location == 0;
              insertedRange = SSInsertedRange(selection, text);
            }
            NSString *issue = validate();
            if (issue) return issue;
            if (!desk.pasteDelivery.ownsStagedText)
              return @"剪貼簿已變更，文字已保存在歷史";
            if (IsSecureEventInputEnabled() || !CGPreflightPostEventAccess())
              return @"輸入權限或安全輸入狀態已變更，已略過貼上";
            if (modifiersHeld())
              return @"修飾鍵狀態已變更，請檢查後重新貼上";
            posted = SSPostPaste(^(CGEventRef event) { CGEventPostToPid(pid, event); });
            return posted ? nil : @"無法建立貼上事件";
          } observeRead:observe retainIfUnchangedSince:manual ? nil : @(desk.recordingBoardChange)
             completion:^(NSString *failure) {
            boardReason = desk.pasteDelivery.failureReason;
            SSOutputDone verified = ^(NSString *issue) {
              if (!manual) {
                if (issue) SSStopCorrectionForGeneration(gen);
                else {
                  desk.verifiedInputGeneration = gen;
                  SSConfirmCorrection(gen, NO);
                }
              }
              inserted(issue);
            };
            // A failed snapshot precedes clipboard mutation and dispatch.
            // Only a writable, still-focused original editor with an empty
            // selection is eligible. Never fall through from a posted chord.
            if (failure && desk.pasteDelivery.snapshotUnavailable && !windowOnly &&
                !posted && window && [stage isEqual:@"clipboard"] &&
                ([role isEqual:@"AXTextArea"] || [role isEqual:@"AXTextField"])) {
              stage = @"directCheck";
              Boolean writable = false;
              NSRange caret = selectionOf(field);
              NSRange range = SSInsertedRange(caret, text);
              if (range.location != NSNotFound && caret.length == 0 &&
                  AXUIElementIsAttributeSettable(field, kAXSelectedTextAttribute, &writable) == kAXErrorSuccess &&
                  writable && [role isEqual:editorRole(original)] && safeTextField(field) &&
                  [window isEqual:elementForPID((AXUIElementRef)CFRetain(field), kAXWindowAttribute, pid, NULL)] &&
                  NSEqualRanges(caret, selectionOf(field)) && !validate() &&
                  !modifiersHeld() && !IsSecureEventInputEnabled() && CGPreflightPostEventAccess()) {
                direct = YES;
                stage = @"directWrite";
                AXError result = AXUIElementSetAttributeValue(field, kAXSelectedTextAttribute,
                                                               (__bridge CFStringRef)text);
                if (result != kAXErrorSuccess) {
                  verified(@"未確認直接輸入，請檢查原欄位，文字已保存在歷史");
                  return;
                }
                stage = @"receipt";
                SSAwaitReceipt(^SSReceipt(NSString **issue) {
                  return fieldReceipt(field, range, text, validate, NO, issue);
                }, NO, NO, verified);
                return;
              }
            }
            if (failure) {
              verified(failure);
              return;
            }
            if (windowOnly) {
              // A clipboard read may come from a manager, not the editor.
              // Never retry, send Return, learn corrections or report verified.
              stage = @"unverified";
              inserted(clipboardRead ? @"已送出貼上，無法確認欄位內容，請檢查原視窗"
                                     : @"未偵測到剪貼簿讀取，請檢查原視窗，文字已保存在歷史");
              return;
            }
            stage = @"receipt";
            // A receiver may change the pasteboard while consuming the paste.
            // Only the original field's exact range and caret prove receipt.
            // Clipboard ownership is still mandatory for Return and restore.
            NSInteger flags = goOutputFlags();
            SSAwaitReceipt(^SSReceipt(NSString **issue) {
              return fieldReceipt(field, insertedRange, text, validate, awaitingFirstCaret, issue);
            }, YES, !manual && flags >= 0 && (flags & SSOutputReturn), verified);
          }];
        });
      },
      ^NSString * {
        stage = @"return";
        if (manual || windowOnly || direct || !desk.pasteDelivery.ownsStagedText)
          return @"剪貼簿已變更，已略過 Enter";
        NSString *issue = nil;
        if (fieldReceipt(field, insertedRange, text, target, NO, &issue) != SSReceiptConfirmed)
          return @"無法確認原欄位內容，已略過 Enter";
        NSInteger flags = goOutputFlags();
        if (flags < 0) return @"無法讀取設定，已略過 Enter";
        if (!(flags & SSOutputReturn) || !(flags & SSOutputPaste)) return nil;
        issue = target();
        if (issue) return [@"已略過 Enter · " stringByAppendingString:issue];
        if (!desk.pasteDelivery.ownsStagedText || modifiersHeld() || IsSecureEventInputEnabled() ||
            !CGPreflightPostEventAccess())
          return @"輸入狀態已變更，已略過 Enter";
        SSStopCorrectionForGeneration(gen);
        return postKey(pid, kVK_Return, 0) ? nil : @"無法建立 Enter 事件";
      }, finish);
}
// AppKit runs a modal loop while NSTerminateLater is outstanding. Service
// pending delivery checks and the quit reply there as well as in normal mode.
static void onMainRunLoop(void (^block)(void)) {
  CFRunLoopRef loop = CFRunLoopGetMain();
  CFRunLoopPerformBlock(loop,
                        (__bridge CFArrayRef) @[
                          NSDefaultRunLoopMode, NSModalPanelRunLoopMode,
                          NSEventTrackingRunLoopMode
                        ],
                        block);
  CFRunLoopWakeUp(loop);
}
void nativeShutdownReady(int allow) {
  onMainRunLoop(^{
    [desk finishQuit:allow != 0];
  });
}
int nativeBaseline(long long gen, char *s, size_t length, char **message) {
  @autoreleasepool {
    NSString *text = [[NSString alloc] initWithBytes:s
                                              length:length
                                            encoding:NSUTF8StringEncoding];
    __block NSString *issue = nil;
    dispatch_semaphore_t done = dispatch_semaphore_create(0);
    onMainRunLoop(^{
      insertText(gen, text, nil, nil, ^(NSString *error) {
        issue = error;
        dispatch_semaphore_signal(done);
      });
    });
    dispatch_semaphore_wait(done, DISPATCH_TIME_FOREVER);
    if (issue) {
      *message = strdup(issue.UTF8String);
      return 0;
    }
    return 1;
  }
}
void nativeFinish(long long gen, char *s, size_t length, int paste,
                  char *code) {
  @autoreleasepool {
    NSString *text = [[NSString alloc] initWithBytes:s
                                              length:length
                                            encoding:NSUTF8StringEncoding],
             *finalState = str(code);
    onMainRunLoop(^{
      [desk stop:gen];
      void (^finish)(NSString *) = ^(NSString *error) {
        NSString *state = error ?: finalState;
        if (!error && desk.verifiedInputGeneration == gen &&
            [state isEqualToString:@"已存入歷史"])
          state = paste ? @"已輸入並存入歷史" : @"已輸入原文並存入歷史";
        nativeStatus((char *)state.UTF8String, 0);
        desk.target = nil;
        desk.focus = nil;
        desk.recordingWindow = nil;
        desk.recordingUnpublished = NO;
        desk.recordingSecure = NO;
        goReleased(gen);
      };
      if (paste)
        insertText(gen, text, nil, nil, finish);
      else
        finish(nil);
    });
  }
}
NSString *SSYieldProfileShortcuts(void) {
  if (desk.shortcutsLent)
    return @"已有另一個候選使用快捷鍵";
  if (desk.busy || desk.pasteDelivery.pending || !goCanOpenProfile())
    return @"請等目前工作結束後再開啟其他資料";
  for (SSGlobalShortcut *binding in
       @[ desk.recordingShortcut, desk.resultCopyShortcut ]) {
    if (!binding.activeTrigger)
      continue;
    NSString *issue = [binding applyTrigger:binding.activeTrigger
                                    enabled:NO
                                       save:nil];
    if (issue) {
      [desk reloadShortcut];
      [desk reloadCopyShortcut];
      return issue;
    }
  }
  SSStopCorrection();
  desk.shortcutsLent = YES;
  [desk updateEscape];
  desk.settings.shortcutSwitch.enabled = desk.settings.shortcutPicker.enabled =
      desk.settings.resultCopySettings.enabled = NO;
  [desk shortcutState:@"另一個候選使用快捷鍵"];
  return nil;
}
void SSResumeProfileShortcuts(void) {
  if (!desk.shortcutsLent)
    return;
  desk.shortcutsLent = NO;
  [desk updateEscape];
  desk.settings.shortcutSwitch.enabled = desk.settings.shortcutPicker.enabled = !desk.busy;
  desk.settings.resultCopySettings.enabled = YES;
  NSString *activeState = desk.busy ? desk.state : nil;
  [desk reloadShortcut];
  [desk reloadCopyShortcut];
  if (activeState)
    nativeStatus((char *)activeState.UTF8String, 1);
}
void nativeImportProgress(long long files) {
  dispatch_async(dispatch_get_main_queue(), ^{
    [desk.importer copiedFiles:files];
  });
}
void nativeOllamaFinished(char *json) {
  @autoreleasepool {
    NSDictionary *result=json?[NSJSONSerialization JSONObjectWithData:[NSData dataWithBytes:json length:strlen(json)] options:0 error:nil]:nil;
    dispatch_async(dispatch_get_main_queue(), ^{
      [desk.writing ollamaFinished:result];
      if (![result[@"OK"] boolValue]) {
        NSString *issue = result[@"Message"] ?: @"本機模型操作失敗";
        nativeNotice((char *)issue.UTF8String);
      }
    });
  }
}
void nativeImportResult(char *json) {
  @autoreleasepool {
    NSData *data = json ? [NSData dataWithBytes:json length:strlen(json)] : nil;
    NSDictionary *result = data ? [NSJSONSerialization JSONObjectWithData:data
                                                                  options:0
                                                                    error:nil]
                                : nil;
    dispatch_async(dispatch_get_main_queue(), ^{
      [desk.importer finished:result];
    });
  }
}
void nativeSubtitleDone(long long generation, char *issue) {
  @autoreleasepool {
    NSString *message = str(issue);
    dispatch_async(dispatch_get_main_queue(), ^{
      [desk.subtitles finished:generation message:message];
    });
  }
}
void nativeComparisonProgress(long long gen,int n,char *p) {
  @autoreleasepool {
    NSString *profile=str(p);
    dispatch_async(dispatch_get_main_queue(),^{[desk.history comparisonProgress:gen completed:n profile:profile];});
  }
}
void nativeComparisonResult(long long gen,char *json) {
  @autoreleasepool {
    NSString *data=json?str(json):nil;
    dispatch_async(dispatch_get_main_queue(),^{[desk.history comparisonResult:gen data:data];});
  }
}
void nativeHistoryPreview(char *key, char *json) {
  NSString *token = str(key);
  NSString *data = json ? str(json) : nil;
  dispatch_async(dispatch_get_main_queue(), ^{
    [desk.history receivedPreview:data token:token];
  });
}
void nativeHistoryPage(long long revision, char *json) {
  NSString *value = json ? str(json) : nil;
  dispatch_async(dispatch_get_main_queue(), ^{
    [desk.history receivedPage:value revision:revision];
  });
}
