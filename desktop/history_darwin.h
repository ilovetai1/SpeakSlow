#import <AppKit/AppKit.h>

@interface SSHistoryWindow : NSWindowController
- (void)openHistoryBusy:(BOOL)busy;
- (void)jobState:(NSString *)message active:(BOOL)active;
- (void)receivedPreview:(NSString *)json token:(NSString *)token;
- (void)comparisonProgress:(long long)gen completed:(int)n profile:(NSString *)profile;
- (void)comparisonResult:(long long)gen data:(NSString *)data;
- (void)receivedPage:(NSString *)json revision:(long long)revision;
@end
