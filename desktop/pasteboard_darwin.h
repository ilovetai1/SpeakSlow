#import <AppKit/AppKit.h>

// All delivery methods run on the main thread. The ordinary path completes
// on post or rejection. An idle callback runs after clipboard restoration.
@interface SSPasteboardDelivery : NSObject
- (instancetype)initWithBoard:(NSPasteboard *)board
                restoreFailed:(void (^)(void))failed;
@property(nonatomic, readonly) BOOL pending;
// Fixed, content-free metadata for the current completion only.
@property(nonatomic, readonly) NSString *failureReason;
@property(nonatomic, readonly) BOOL snapshotUnavailable;
@property(nonatomic, readonly) BOOL ownsStagedText;
// Explicit user copy; returns a user-facing failure or nil on success.
- (BOOL)copyFallback:(NSString *)text ifUnchangedSince:(NSInteger)change;
- (NSString *)copyResult:(NSString *)text;
- (void)sendText:(NSString *)text
        validate:(NSString * (^)(void))validate
            post:(NSString * (^)(void))post
      completion:(void (^)(NSString *error))completion;
// For an unpublished editor, defer completion to restoration. A read is
// advisory only. It cannot identify the reader or prove actual insertion.
- (void)sendText:(NSString *)text
        validate:(NSString * (^)(void))validate
            post:(NSString * (^)(void))post
     observeRead:(void (^)(BOOL read))observeRead
      completion:(void (^)(NSString *error))completion;
// A recording may retain its transcript only if the board is unchanged
// since capture. nil preserves the original snapshot/restore policy.
- (void)sendText:(NSString *)text
        validate:(NSString * (^)(void))validate
            post:(NSString * (^)(void))post
     observeRead:(void (^)(BOOL read))observeRead
     retainIfUnchangedSince:(NSNumber *)change
      completion:(void (^)(NSString *error))completion;
- (void)whenSettled:(void (^)(BOOL restored))callback;
@end
