#import <AppKit/AppKit.h>
NSString *SSYieldProfileShortcuts(void);
void SSResumeProfileShortcuts(void);
@interface SSImportWindow : NSWindowController <NSWindowDelegate, NSTextFieldDelegate>
- (void)showSnapshot:(NSString *)snapshot;
- (void)copiedFiles:(long long)count;
- (void)finished:(NSDictionary *)result;
@end
