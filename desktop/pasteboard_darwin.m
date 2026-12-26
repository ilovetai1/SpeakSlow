#import "pasteboard_darwin.h"

// A promised string lets us observe a request without inspecting clipboard
// contents. Other programs (e.g. clipboard managers) can also request it.
@interface SSPasteReadProbe : NSObject <NSPasteboardItemDataProvider>
@property(nonatomic, copy) NSString *text;
@property(atomic) BOOL posted;
@property(atomic) BOOL requested;
@end
@implementation SSPasteReadProbe
- (void)pasteboard:(NSPasteboard *)board item:(NSPasteboardItem *)item
     provideDataForType:(NSPasteboardType)type {
  if ([item setString:self.text forType:type] && self.posted) self.requested = YES;
}
@end

typedef void (^Settled)(BOOL);
@implementation SSPasteboardDelivery {
  NSPasteboard *_board;
  void (^_failed)(void);
  BOOL _pending;
  NSString *_failureReason;
  BOOL _snapshotUnavailable;
  NSInteger _stagedChangeCount;
  NSMutableArray<Settled> *_waiters;
}

- (instancetype)initWithBoard:(NSPasteboard *)board
                restoreFailed:(void (^)(void))failed {
  self = [super init];
  if (self) {
    _board = board;
    _failed = [failed copy];
    _waiters = [NSMutableArray array];
  }
  return self;
}
- (NSString *)failureReason { return _failureReason ?: @"none"; }
- (BOOL)snapshotUnavailable { return _snapshotUnavailable; }
- (BOOL)pending {
  return _pending;
}

- (BOOL)ownsStagedText {
  return _pending && _board.changeCount == _stagedChangeCount;
}

- (BOOL)copyFallback:(NSString *)text ifUnchangedSince:(NSInteger)change {
  if (!text.length || _pending || _board.changeCount != change ||
      _board.accessBehavior == NSPasteboardAccessBehaviorAlwaysDeny) return NO;
  NSArray<NSPasteboardItem *> *items = _board.pasteboardItems;
  if (!items) return NO;
  for (NSPasteboardItem *item in items)
    if ([item.types containsObject:@"org.nspasteboard.ConcealedType"]) return NO;
  return _board.changeCount == change && ![self copyResult:text];
}

- (NSString *)copyResult:(NSString *)text {
  if (!text.length)
    return @"目前沒有可複製的辨識結果";
  if (_pending)
    return @"文字正在輸入，請稍後複製";
  if (_board.accessBehavior == NSPasteboardAccessBehaviorAlwaysDeny)
    return @"無法寫入剪貼簿";
  [_board prepareForNewContentsWithOptions:NSPasteboardContentsCurrentHostOnly];
  return [_board setString:text forType:NSPasteboardTypeString]
             ? nil
             : @"無法寫入剪貼簿";
}

- (void)whenSettled:(Settled)callback {
  if (_pending)
    [_waiters addObject:[callback copy]];
  else
    callback(YES);
}

- (void)settle:(BOOL)restored {
  NSArray<Settled> *waiting = [_waiters copy];
  [_waiters removeAllObjects];
  _pending = NO;
  if (!restored)
    _failed();
  // An earlier waiter may start another paste. Later requests (including
  // Quit) must observe that restoration too.
  for (Settled callback in waiting) {
    if (restored)
      [self whenSettled:callback];
    else
      callback(NO);
  }
}

- (NSArray<NSPasteboardItem *> *)snapshot:(NSString **)error {
  *error = @"無法保留原剪貼簿，請從歷史複製文字";
  _failureReason = @"access-denied";
  if (_board.accessBehavior == NSPasteboardAccessBehaviorAlwaysDeny)
    return nil;
  _failureReason = @"items-unavailable";
  NSArray<NSPasteboardItem *> *items = _board.pasteboardItems;
  if (!items)
    return nil; // Retrieval failed; an empty array is a valid board.
  for (NSPasteboardItem *item in items) {
    if ([item.types containsObject:@"org.nspasteboard.ConcealedType"]) {
      _failureReason = @"concealed";
      *error = @"剪貼簿含受保護內容，請從歷史複製文字";
      return nil;
    }
  }
  NSMutableArray *saved = [NSMutableArray arrayWithCapacity:items.count];
  NSUInteger remaining = 8 * 1024 * 1024;
  for (NSPasteboardItem *item in items) {
    NSPasteboardItem *copy = [NSPasteboardItem new];
    NSArray *types = item.types;
    if (!types.count) {
      _failureReason = @"missing-types";
      return nil;
    }
    for (NSPasteboardType type in types) {
      NSData *data = [item dataForType:type];
      if (!data || data.length > remaining) {
        _failureReason = data ? @"snapshot-limit" : @"missing-representation";
        _snapshotUnavailable = YES;
        return nil;
      }
      if (![copy setData:data forType:type]) {
        _failureReason = @"snapshot-copy";
        return nil;
      }
      remaining -= data.length;
    }
    [saved addObject:copy];
  }
  _failureReason = nil;
  return saved;
}

// A new owner wins, even if its string is identical to the staged text.
- (BOOL)restore:(NSArray<NSPasteboardItem *> *)saved ownership:(NSInteger)ours {
  if (_board.changeCount != ours)
    return YES;
  NSInteger restoring = [_board
      prepareForNewContentsWithOptions:NSPasteboardContentsCurrentHostOnly];
  if (!saved.count || _board.changeCount != restoring)
    return YES;
  return [_board writeObjects:saved];
}

- (void)sendText:(NSString *)text
        validate:(NSString * (^)(void))validate
            post:(NSString * (^)(void))post
      completion:(void (^)(NSString *))completion {
  [self sendText:text validate:validate post:post observeRead:nil completion:completion];
}

- (void)sendText:(NSString *)text
        validate:(NSString * (^)(void))validate
            post:(NSString * (^)(void))post
     observeRead:(void (^)(BOOL))observeRead
      completion:(void (^)(NSString *))completion {
  [self sendText:text validate:validate post:post observeRead:observeRead
      retainIfUnchangedSince:nil completion:completion];
}

- (void)sendText:(NSString *)text
        validate:(NSString * (^)(void))validate
            post:(NSString * (^)(void))post
     observeRead:(void (^)(BOOL))observeRead
     retainIfUnchangedSince:(NSNumber *)change
      completion:(void (^)(NSString *))completion {
  if (!text.length) {
    completion(@"沒有可輸入的文字");
    return;
  }
  if (_pending) {
    [self whenSettled:^(BOOL restored) {
      if (restored)
        [self sendText:text validate:validate post:post observeRead:observeRead retainIfUnchangedSince:change completion:completion];
      else {
        _failureReason = @"previous-restore";
        _snapshotUnavailable = NO;
        completion(@"無法還原先前的剪貼簿，請從歷史複製文字");
      }
    }];
    return;
  }
  _pending = YES;
  _snapshotUnavailable = NO;
  _failureReason = nil;
  NSString *error = validate();
  if (error) _failureReason = @"target-before-snapshot";
  NSInteger before = _board.changeCount;
  BOOL retain = change && change.integerValue == before && text.length;
  NSArray *saved = nil;
  if (!error) {
    NSString *snapshotError = nil;
    saved = [self snapshot:&snapshotError];
    // The user's requested persistent transcript makes the oversized snapshot
    // unnecessary only when no newer copy was made and no protected type exists.
    BOOL oversized = retain && [_failureReason isEqual:@"snapshot-limit"];
    if (oversized) {
      _snapshotUnavailable = NO;
      _failureReason = @"retained-oversize";
    }
    error = saved || oversized ? validate() : snapshotError;
    retain = retain && (saved || oversized);
    if ((saved || oversized) && error) _failureReason = @"target-after-snapshot";
    if (_board.changeCount != before) {
      _failureReason = @"changed-during-snapshot";
      _snapshotUnavailable = NO;
      error = @"剪貼簿已變更，請從歷史複製文字";
    }
  }
  if (error) {
    completion(error);
    [self settle:YES];
    return;
  }

  if (_board.changeCount != before) {
    _failureReason = @"owner-before-stage";
    completion(@"剪貼簿已變更，文字已保存在歷史");
    [self settle:YES];
    return;
  }
  NSInteger ours = [_board
      prepareForNewContentsWithOptions:NSPasteboardContentsCurrentHostOnly];
  _stagedChangeCount = ours;
  SSPasteReadProbe *probe = nil;
  BOOL written = NO;
  if (_board.changeCount == ours) {
    if (observeRead) {
      probe = [SSPasteReadProbe new];
      probe.text = text;
      NSPasteboardItem *item = [NSPasteboardItem new];
      written = [item setDataProvider:probe forTypes:@[NSPasteboardTypeString]] &&
                [_board writeObjects:@[item]];
    } else {
      written = [_board setString:text forType:NSPasteboardTypeString];
    }
  }
  if (_board.changeCount != ours) {
    _failureReason = @"owner-at-stage";
    error = @"剪貼簿已變更，文字已保存在歷史";
  } else if (!written) {
    _failureReason = @"write";
    error = @"無法寫入剪貼簿，文字已保存在歷史";
  } else {
    error = validate();
    if (error) _failureReason = @"target-before-post";
    if (!error && _board.changeCount != ours) {
      _failureReason = @"owner-before-post";
      error = @"剪貼簿已變更，文字已保存在歷史";
    }
    if (!error) {
      probe.posted = YES;
      error = post();
    }
  }
  if (error) {
    BOOL restored = retain && written ? YES : (saved ? [self restore:saved ownership:ours] : NO);
    if (retain && written && probe && _board.changeCount == ours)
      restored = [_board setString:text forType:NSPasteboardTypeString];
    completion(error);
    [self settle:restored];
    return;
  }

  // Keep the previous 750 ms consumption window, including while AppKit is
  // tracking a menu or waiting in its deferred-termination modal loop.
  NSTimer *timer = [NSTimer timerWithTimeInterval:.75
                                          repeats:NO
                                            block:^(NSTimer *unused) {
                                              BOOL read = probe.requested;
                                              // Materialize promised text before releasing the observer;
                                              // only replace our own board, never a receiver's newer copy.
                                              BOOL restored = retain && written ? YES : (saved ? [self restore:saved ownership:ours] : NO);
                                              if (retain && probe && _board.changeCount == ours)
                                                restored = [_board setString:text forType:NSPasteboardTypeString];
                                              if (observeRead) {
                                                observeRead(read);
                                                completion(restored ? nil : @"無法還原原剪貼簿");
                                              }
                                              [self settle:restored];
                                            }];
  NSRunLoop *loop = NSRunLoop.mainRunLoop;
  [loop addTimer:timer forMode:NSRunLoopCommonModes];
  [loop addTimer:timer forMode:NSModalPanelRunLoopMode];
  if (!observeRead) completion(nil);
}
@end
