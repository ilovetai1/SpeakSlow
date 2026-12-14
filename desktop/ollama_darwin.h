#import <AppKit/AppKit.h>
@interface SSOllamaView : NSView <NSTableViewDataSource, NSTableViewDelegate>
- (void)readSettings;
- (void)begin:(NSString *)op model:(NSString *)model;
- (void)finished:(NSDictionary *)result;
@end
