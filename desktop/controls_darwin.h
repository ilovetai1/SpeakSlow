#import <AppKit/AppKit.h>

// UI only. The desktop owns the recording, delivery and shortcut lifetimes.
NSMenu *SSStatusMenu(id target);

@interface SSControlsView : NSView
@property(nonatomic, readonly) NSTextField *shortcutHint;
@property(nonatomic, readonly) NSButton *pinButton;
- (void)updateRecording:(BOOL)recording;
- (void)showStats:(long long)uses characters:(long long)characters;
@property(nonatomic, readonly) NSButton *cancelButton;
@property(nonatomic, readonly) NSButton *fileResultsButton;
- (instancetype)initWithTarget:(id)target;
- (void)showStatus:(NSString *)status;
- (void)showResult:(NSString *)text provisional:(BOOL)provisional;
@end

@interface SSSettingsView : NSView
@property(nonatomic, readonly) NSPopUpButton *mode;
@property(nonatomic, readonly) NSDictionary<NSString *, NSButton *> *switches;
@property(nonatomic, readonly) NSSlider *opacity;
@property(nonatomic, readonly) NSTextField *opacityLabel;
@property(nonatomic, readonly) NSTextField *notice;
@property(nonatomic, readonly) NSButton *resultCopySettings;
@property(nonatomic, readonly) NSButton *pasteSwitch;
@property(nonatomic, readonly) NSButton *enterSwitch;
@property(nonatomic, readonly) NSButton *shortcutSwitch;
@property(nonatomic, readonly) NSPopUpButton *shortcutPicker;
@property(nonatomic, readonly) NSPopUpButton *micPicker;
@property(nonatomic, readonly) NSTextField *micNote;

- (instancetype)initWithTarget:(id)target;
- (void)showMicrophoneAccess:(NSString *)microphone accessibility:(BOOL)trusted;
@end
