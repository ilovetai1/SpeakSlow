#import <AppKit/AppKit.h>
#import <Carbon/Carbon.h>

@interface SSGlobalShortcut : NSObject
@property(nonatomic, readonly) NSString *activeTrigger;
@property(nonatomic, readonly) UInt32 activeIdentifier;
+ (NSArray<NSArray<NSString *> *> *)choices;
+ (NSString *)nameForTrigger:(NSString *)trigger;
- (instancetype)initWithSignature:(OSType)signature
                           action:(void (^)(void))action;

// Register the proposed shortcut before persisting it. Retain the current
// binding if either acquisition or the SQLite transaction fails.
- (NSString *)applyTrigger:(NSString *)trigger
                   enabled:(BOOL)enabled
                      save:(BOOL (^)(void))save;
- (BOOL)carbonEvent:(UInt32)identifier
            pressed:(BOOL)pressed
               time:(NSTimeInterval)time;
@end

// Modifier monitors receive flagsChanged, including the side-specific masks.
BOOL SSModifierPressed(NSString *trigger, unsigned short keyCode,
                       NSUInteger flags, NSUInteger *previousMask,
                       NSTimeInterval time, NSTimeInterval *lastDown);
