#import <AppKit/AppKit.h>
@interface SSWritingWindow : NSObject
- (void)show;
- (void)showDictionary;
- (void)showOllama:(NSString *)action model:(NSString *)model;
- (void)ollamaFinished:(NSDictionary *)result;
@end
