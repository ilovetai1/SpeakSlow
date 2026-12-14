#import <AppKit/AppKit.h>
@interface SSSubtitleWindow
    : NSWindowController <NSWindowDelegate, NSTextFieldDelegate>
- (void)show;
- (void)finished:(long long)generation message:(NSString *)message;
@end
