#import "../desktop/reader_darwin.h"
#import <AppKit/AppKit.h>

// Send commands on the same event turn, before AVSpeechSynthesizer can deliver
// its asynchronous start/finish callbacks. Never emit the utterance in output.
static BOOL waitFor(BOOL (^complete)(void)) {
  NSDate *limit = [NSDate dateWithTimeIntervalSinceNow:20];
  while (!complete() && limit.timeIntervalSinceNow > 0)
    [NSRunLoop.mainRunLoop
        runUntilDate:[NSDate dateWithTimeIntervalSinceNow:0.02]];
  return complete();
}

int main(void) {
  @autoreleasepool {
    [NSApplication sharedApplication];
    __block NSString *state = nil;
    __block unsigned starts = 0;
    SSReader *reader = [[SSReader alloc] initWithChange:^(NSString *status) {
      state = status;
      if ([status isEqual:@"朗讀中"])
        starts++;
    }];
    NSString *longText = [@"語音測試。" stringByPaddingToLength:300
                                                     withString:@"語音測試。"
                                                startingAtIndex:0];
    [reader read:longText];
    [reader read:longText];
    [reader stop];
    if (!waitFor(^BOOL {
          return !reader.active && [state isEqual:@"已停止朗讀"];
        }))
      return 1;
    if (starts != 0)
      return 2;
    [reader read:longText];
    [reader read:longText];
    [reader read:@"完成。"];
    if (!waitFor(^BOOL {
          return !reader.active && [state isEqual:@"朗讀完畢"];
        }))
      return 3;
    if (starts != 1)
      return 4;
    puts("{\"stop_before_start\":true,\"pending_replacement_cleared\":true,"
         "\"latest_replacement_only\":true}");
    return 0;
  }
}
