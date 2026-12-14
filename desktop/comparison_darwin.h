#import <AppKit/AppKit.h>

@interface SSAppleComparison
    : NSWindowController <NSWindowDelegate, NSTextViewDelegate>
- (void)showForRecord:(long long)record;
- (void)progress:(long long)generation
       completed:(int)completed
         profile:(NSString *)profile;
- (void)finished:(long long)generation result:(NSDictionary *)result;
@end
