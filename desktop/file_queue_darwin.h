#import <AppKit/AppKit.h>

@interface SSFileQueueWindow : NSWindowController <NSTableViewDataSource, NSTableViewDelegate>
- (void)refresh;
@end
