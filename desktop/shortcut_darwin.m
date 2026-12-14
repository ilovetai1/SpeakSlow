#import "shortcut_darwin.h"
#import "accelerator_darwin.h"
#import <ApplicationServices/ApplicationServices.h>
#import <IOKit/hidsystem/IOLLEvent.h>

static const NSTimeInterval lostReleaseInterval = .6; // v2 TypeLess threshold
BOOL SSModifierPressed(NSString *trigger, unsigned short keyCode,
                       NSUInteger flags, NSUInteger *previousMask,
                       NSTimeInterval time, NSTimeInterval *lastDown) {
  NSUInteger allowed = 0;
  if ([trigger isEqual:@"default"] || [trigger isEqual:@"altRight"])
    allowed |= NX_DEVICERALTKEYMASK;
  if ([trigger isEqual:@"default"] || [trigger isEqual:@"ctrlRight"])
    allowed |= NX_DEVICERCTLKEYMASK;
  NSUInteger bit = keyCode == kVK_RightOption    ? NX_DEVICERALTKEYMASK
                   : keyCode == kVK_RightControl ? NX_DEVICERCTLKEYMASK
                                                 : 0;
  if (!(bit & allowed))
    return NO;
  NSUInteger current = flags & allowed, previous = *previousMask;
  *previousMask = current;
  if (!(current & bit))
    return NO;
  BOOL missedRelease = current == bit && previous == bit &&
                       time - *lastDown >= lostReleaseInterval;
  *lastDown = time;
  return !(previous & current) || missedRelease;
}

@interface SSKeyBinding : NSObject
@property NSString *trigger;
@property UInt32 identifier;
@property EventHotKeyRef carbon;
@property UInt32 keyCode;
@property UInt32 modifiers;
@property id localMonitor;
@property id globalMonitor;
@property NSUInteger modifierMask;
@property NSTimeInterval lastDown;
@property BOOL carbonDown;
- (BOOL)retire;
@end
@implementation SSKeyBinding
- (BOOL)retire {
  if (_localMonitor) {
    [NSEvent removeMonitor:_localMonitor];
    _localMonitor = nil;
  }
  if (_globalMonitor) {
    [NSEvent removeMonitor:_globalMonitor];
    _globalMonitor = nil;
  }
  if (_carbon) {
    if (UnregisterEventHotKey(_carbon) != noErr)
      return NO;
    _carbon = NULL;
  }
  return YES;
}
- (void)dealloc {
  [self retire];
}
@end

@implementation SSGlobalShortcut {
  SSKeyBinding *_binding;
  UInt32 _nextIdentifier;
  void (^_action)(void);
  OSType _signature;
}
+ (NSArray<NSArray<NSString *> *> *)choices {
  return @[
    @[ @"candidate", @"Control + Option + 空白鍵" ],
    @[ @"default", @"右 Option 或右 Control" ], @[ @"altRight", @"右 Option" ],
    @[ @"ctrlRight", @"右 Control" ], @[ @"f8", @"F8" ], @[ @"f9", @"F9" ],
    @[ @"f10", @"F10" ]
  ];
}
+ (NSString *)nameForTrigger:(NSString *)trigger {
  for (NSArray *choice in [self choices])
    if ([choice[0] isEqual:trigger])
      return choice[1];
  return nil;
}
- (instancetype)initWithSignature:(OSType)signature
                           action:(void (^)(void))action {
  self = [super init];
  if (self) {
    _action = [action copy];
    _signature = signature;
    _nextIdentifier = 2;
  }
  return self;
}
- (NSString *)activeTrigger {
  return _binding.trigger;
}
- (UInt32)activeIdentifier {
  return _binding.identifier;
}
- (BOOL)carbonEvent:(UInt32)identifier
            pressed:(BOOL)pressed
               time:(NSTimeInterval)time {
  SSKeyBinding *b = _binding;
  if (!b.carbon || identifier != b.identifier)
    return NO;
  if (!pressed) {
    b.carbonDown = NO;
    return YES;
  }
  BOOL repeated = b.carbonDown && time - b.lastDown < lostReleaseInterval;
  b.lastDown = time;
  b.carbonDown = YES;
  if (!repeated)
    _action();
  return YES;
}
- (NSString *)acquire:(SSKeyBinding *)b {
  NSDictionary *keys = @{
    @"candidate" : @(kVK_Space),
    @"f8" : @(kVK_F8),
    @"f9" : @(kVK_F9),
    @"f10" : @(kVK_F10)
  };
  NSNumber *code = keys[b.trigger];
  BOOL copyAction = _signature == 'SpCp';
  UInt32 key = code.unsignedIntValue;
  UInt32 mods = [b.trigger isEqual:@"candidate"] ? controlKey | optionKey : 0;
  if (copyAction && !SSCopyAccelerator(b.trigger, &key, &mods))
    return @"複製快捷鍵無效，請更換組合鍵";
  if (copyAction || code) {
    EventHotKeyRef ref = NULL;
    OSStatus status = RegisterEventHotKey(
        key, mods, (EventHotKeyID){_signature, b.identifier},
        GetApplicationEventTarget(), kEventHotKeyExclusive, &ref);
    if (status != noErr || !ref)
      return copyAction ? @"複製快捷鍵已被占用或無法註冊"
                        : @"無法註冊錄音快捷鍵，請確認是否已被占用";
    b.carbon = ref;
    b.keyCode = key;
    b.modifiers = mods;
    return nil;
  }
  if (!AXIsProcessTrusted())
    return @"右側修飾鍵需要輔助使用權限";
  __weak SSGlobalShortcut *owner = self;
  __weak SSKeyBinding *weakBinding = b;
  void (^handle)(NSEvent *) = ^(NSEvent *event) {
    SSGlobalShortcut *self = owner;
    SSKeyBinding *binding = weakBinding;
    if (!self || !binding || self->_binding != binding)
      return;
    NSUInteger mask = binding.modifierMask;
    NSTimeInterval last = binding.lastDown;
    BOOL press =
        SSModifierPressed(binding.trigger, event.keyCode, event.modifierFlags,
                          &mask, event.timestamp, &last);
    binding.modifierMask = mask;
    binding.lastDown = last;
    if (press)
      self->_action();
  };
  b.globalMonitor =
      [NSEvent addGlobalMonitorForEventsMatchingMask:NSEventMaskFlagsChanged
                                             handler:handle];
  b.localMonitor =
      [NSEvent addLocalMonitorForEventsMatchingMask:NSEventMaskFlagsChanged
                                            handler:^NSEvent *(NSEvent *e) {
                                              handle(e);
                                              return e;
                                            }];
  if (!b.globalMonitor || !b.localMonitor)
    return @"系統未允許監聽錄音修飾鍵";
  return nil;
}
- (NSString *)applyTrigger:(NSString *)trigger
                   enabled:(BOOL)enabled
                      save:(BOOL (^)(void))save {
  BOOL sameKey = [_binding.trigger isEqual:trigger];
  if (_signature == 'SpCp') {
    UInt32 key = 0, mods = 0;
    if (enabled && !SSCopyAccelerator(trigger, &key, &mods))
      return @"複製快捷鍵無效，請更換組合鍵";
    // Aliases can resolve to the current key. Reuse its exclusive reservation.
    sameKey = _binding && _binding.keyCode == key && _binding.modifiers == mods;
  } else if (![[self class] nameForTrigger:trigger])
    return @"錄音快捷鍵設定無效";
  if (enabled && sameKey) {
    if (!_binding.carbon && !AXIsProcessTrusted()) {
      [_binding retire];
      _binding = nil;
      return @"右側修飾鍵需要輔助使用權限";
    }
    if (save && !save())
      return @"快捷鍵設定儲存失敗";
    _binding.trigger = trigger;
    return nil;
  }
  SSKeyBinding *next = nil;
  if (enabled) {
    next = [SSKeyBinding new];
    next.trigger = trigger;
    next.identifier = ++_nextIdentifier;
    NSString *error = [self acquire:next];
    if (error)
      return error;
  }
  if (save && !save())
    return @"快捷鍵設定儲存失敗";
  SSKeyBinding *old = _binding;
  _binding = next;
  if (old && ![old retire])
    return @"設定已更新，但舊快捷鍵未能釋放";
  return nil;
}
@end
