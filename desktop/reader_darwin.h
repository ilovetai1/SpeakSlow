#import <AVFoundation/AVFoundation.h>

// All commands and state notifications run on the AppKit main thread.
@interface SSReader : NSObject <AVSpeechSynthesizerDelegate>
@property(nonatomic, readonly) BOOL active;
- (instancetype)initWithChange:(void (^)(NSString *status))change;
- (void)read:(NSString *)text;
- (void)stop;
@end
