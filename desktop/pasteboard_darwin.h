#import <AppKit/AppKit.h>

// All methods run on the main thread. A request completes when its paste event
// is posted or rejected. An idle callback runs after clipboard restoration.
@interface SSPasteboardDelivery : NSObject
- (instancetype)initWithBoard:(NSPasteboard *)board
                restoreFailed:(void (^)(void))failed;
@property(nonatomic, readonly) BOOL pending;
@property(nonatomic, readonly) BOOL ownsStagedText;
// Explicit user copy; returns a user-facing failure or nil on success.
- (NSString *)copyResult:(NSString *)text;
- (void)sendText:(NSString *)text
        validate:(NSString * (^)(void))validate
            post:(NSString * (^)(void))post
      completion:(void (^)(NSString *error))completion;
- (void)whenSettled:(void (^)(BOOL restored))callback;
@end
