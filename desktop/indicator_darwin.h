#import <AppKit/AppKit.h>

typedef struct {
  NSRect frame;
  NSRect visible;
} SSDisplayArea;

// AppKit geometry is in global points with the origin at the bottom left.
BOOL SSIndicatorFrame(NSPoint cursor, const SSDisplayArea *areas,
                      NSUInteger count, NSRect *result);

@interface SSWorkIndicator : NSObject
- (instancetype)initWithFailureHandler:(void (^)(NSString *message))handler;
- (void)showStatus:(NSString *)text;
- (void)hide;
@end
