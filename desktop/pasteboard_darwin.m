#import "pasteboard_darwin.h"

typedef void (^Settled)(BOOL);
@implementation SSPasteboardDelivery {
  NSPasteboard *_board;
  void (^_failed)(void);
  BOOL _pending;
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
- (BOOL)pending {
  return _pending;
}

- (BOOL)ownsStagedText {
  return _pending && _board.changeCount == _stagedChangeCount;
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
  if (_board.accessBehavior == NSPasteboardAccessBehaviorAlwaysDeny)
    return nil;
  NSArray<NSPasteboardItem *> *items = _board.pasteboardItems;
  if (!items)
    return nil; // Retrieval failed; an empty array is a valid board.
  for (NSPasteboardItem *item in items) {
    if ([item.types containsObject:@"org.nspasteboard.ConcealedType"]) {
      *error = @"剪貼簿含受保護內容，請從歷史複製文字";
      return nil;
    }
  }
  NSMutableArray *saved = [NSMutableArray arrayWithCapacity:items.count];
  NSUInteger remaining = 8 * 1024 * 1024;
  for (NSPasteboardItem *item in items) {
    NSPasteboardItem *copy = [NSPasteboardItem new];
    NSArray *types = item.types;
    if (!types.count)
      return nil;
    for (NSPasteboardType type in types) {
      NSData *data = [item dataForType:type];
      if (!data || data.length > remaining || ![copy setData:data forType:type])
        return nil;
      remaining -= data.length;
    }
    [saved addObject:copy];
  }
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
  if (_pending) {
    [self whenSettled:^(BOOL restored) {
      if (restored)
        [self sendText:text validate:validate post:post completion:completion];
      else
        completion(@"無法還原先前的剪貼簿，請從歷史複製文字");
    }];
    return;
  }
  _pending = YES;
  NSString *error = validate();
  NSInteger before = _board.changeCount;
  NSArray *saved = nil;
  if (!error) {
    NSString *snapshotError = nil;
    saved = [self snapshot:&snapshotError];
    error = saved ? validate() : snapshotError;
    if (!error && _board.changeCount != before)
      error = @"剪貼簿已變更，請從歷史複製文字";
  }
  if (error) {
    completion(error);
    [self settle:YES];
    return;
  }

  NSInteger ours = [_board
      prepareForNewContentsWithOptions:NSPasteboardContentsCurrentHostOnly];
  _stagedChangeCount = ours;
  if (_board.changeCount != ours || ![_board setString:text
                                               forType:NSPasteboardTypeString])
    error = @"無法寫入剪貼簿，文字已保存在歷史";
  else if (_board.changeCount != ours)
    error = @"剪貼簿已變更，文字已保存在歷史";
  else {
    error = validate();
    if (!error && _board.changeCount != ours)
      error = @"剪貼簿已變更，文字已保存在歷史";
    if (!error)
      error = post();
  }
  if (error) {
    BOOL restored = [self restore:saved ownership:ours];
    completion(error);
    [self settle:restored];
    return;
  }

  // Keep the previous 750 ms consumption window, including while AppKit is
  // tracking a menu or waiting in its deferred-termination modal loop.
  NSTimer *timer = [NSTimer timerWithTimeInterval:.75
                                          repeats:NO
                                            block:^(NSTimer *unused) {
                                              [self settle:[self restore:saved
                                                               ownership:ours]];
                                            }];
  NSRunLoop *loop = NSRunLoop.mainRunLoop;
  [loop addTimer:timer forMode:NSRunLoopCommonModes];
  [loop addTimer:timer forMode:NSModalPanelRunLoopMode];
  completion(nil);
}
@end
