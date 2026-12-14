#import <AppKit/AppKit.h>

// UI only. The desktop owns the recording, delivery and shortcut lifetimes.
@interface SSControlsView : NSView
@property(nonatomic, readonly) NSTextField *shortcutHint;
@property(nonatomic, readonly) NSButton *cancelButton;
@property(nonatomic, readonly) NSButton *fileResultsButton;
@property(nonatomic, readonly) NSTextField *readingStatus;
@property(nonatomic, readonly) NSButton *stopReadingButton;
@property(nonatomic, readonly) NSButton *resultCopySettings;
@property(nonatomic, readonly) NSButton *pasteSwitch;
@property(nonatomic, readonly) NSButton *enterSwitch;
@property(nonatomic, readonly) NSButton *shortcutSwitch;
@property(nonatomic, readonly) NSPopUpButton *shortcutPicker;
@property(nonatomic, readonly) NSPopUpButton *micPicker;
@property(nonatomic, readonly) NSTextField *micNote;

- (instancetype)initWithTarget:(id)target;
- (void)showStatus:(NSString *)status;
- (void)showResult:(NSString *)text provisional:(BOOL)provisional;
- (void)showMicrophoneAccess:(NSString *)microphone accessibility:(BOOL)trusted;
@end
