#import "../desktop/accelerator_darwin.h"
#import "../desktop/shortcut_darwin.h"
#import <IOKit/hidsystem/IOLLEvent.h>

#define CHECK(x)                                                               \
  do {                                                                         \
    if (!(x)) {                                                                \
      fprintf(stderr, "shortcut assertion at line %d\n", __LINE__);            \
      return 1;                                                                \
    }                                                                          \
  } while (0)

// Use the exact registration API used by the app. Never emit input events.
static BOOL available(NSString *key) {
  UInt32 code = 0, mods = 0;
  if (!SSCopyAccelerator(key, &code, &mods))
    return NO;
  EventHotKeyRef ref = NULL;
  if (RegisterEventHotKey(code, mods, (EventHotKeyID){'SSQA', 1},
                          GetApplicationEventTarget(), kEventHotKeyExclusive,
                          &ref) != noErr)
    return NO;
  return UnregisterEventHotKey(ref) == noErr;
}
int main(int argc, const char **argv) {
  @autoreleasepool {
    [NSApplication sharedApplication];
    if (argc == 2)
      return available(@(argv[1])) ? 0 : 2;
    NSMutableArray *keys = [NSMutableArray array];
    for (NSString *key in @[ @"f8", @"f9", @"f10" ])
      if (available(key))
        [keys addObject:key];
    CHECK(keys.count >= 2);
    __block int count = 0;
    SSGlobalShortcut *binding =
        [[SSGlobalShortcut alloc] initWithSignature:'SpV3'
                                             action:^{
                                               count++;
                                             }];
    CHECK(![binding applyTrigger:keys[0] enabled:YES save:nil]);
    UInt32 first = binding.activeIdentifier;
    CHECK([binding carbonEvent:first pressed:YES time:1]);
    CHECK([binding carbonEvent:first pressed:YES time:1.1] && count == 1);
    CHECK([binding carbonEvent:first pressed:NO time:1.2] && count == 1);
    CHECK([binding carbonEvent:first pressed:YES time:1.3] && count == 2);
    CHECK([binding applyTrigger:keys[1]
                        enabled:YES
                           save:^BOOL {
                             return NO;
                           }] != nil);
    CHECK(binding.activeIdentifier == first && available(keys[1]));
    CHECK(![binding applyTrigger:keys[1] enabled:YES save:nil]);
    CHECK(![binding carbonEvent:first pressed:YES time:2] && count == 2);
    CHECK(available(keys[0]));
    CHECK(![binding applyTrigger:keys[1] enabled:NO save:nil] &&
          available(keys[1]));
    CHECK(binding.activeIdentifier == 0);
    UInt32 key = 0, mods = 0;
    CHECK(!SSCopyAccelerator(@"CommandOrControl+Shift+C", &key, &mods));
    CHECK(!SSCopyAccelerator(@"Shift+Cmd+C", &key, &mods));
    CHECK(SSCopyAccelerator(@"Ctrl+Alt+Right", &key, &mods) &&
          key == kVK_RightArrow && mods == (controlKey | optionKey));
    CHECK(!SSCopyAccelerator(@"Cmd+C", &key, &mods) &&
          !SSCopyAccelerator(@"Alt+F4", &key, &mods));
    CHECK(!SSCopyAccelerator(@"Shift+Unknown", &key, &mods));
    SSGlobalShortcut *copy = [[SSGlobalShortcut alloc] initWithSignature:'SpCp'
                                                                  action:^{
                                                                    count++;
                                                                  }];
    CHECK(![copy applyTrigger:keys[1] enabled:YES save:nil]);
    UInt32 copyID = copy.activeIdentifier;
    CHECK([copy carbonEvent:copyID pressed:YES time:3] && count == 3);
    CHECK([copy applyTrigger:@"CommandOrControl+C" enabled:YES save:nil] &&
          copy.activeIdentifier == copyID);
    CHECK(![copy applyTrigger:[keys[1] uppercaseString] enabled:YES save:nil] &&
          copy.activeIdentifier == copyID);
    CHECK(![copy applyTrigger:keys[1] enabled:NO save:nil]);
    NSUInteger m = 0, alt = NX_DEVICERALTKEYMASK, ctrl = NX_DEVICERCTLKEYMASK;
    NSTimeInterval last = 0;
    CHECK(SSModifierPressed(@"default", kVK_RightOption, alt, &m, 1, &last));
    CHECK(!SSModifierPressed(@"default", kVK_RightControl, alt | ctrl, &m, 1.1,
                             &last));
    CHECK(
        !SSModifierPressed(@"default", kVK_RightOption, ctrl, &m, 1.2, &last));
    CHECK(!SSModifierPressed(@"default", kVK_RightControl, 0, &m, 1.3, &last));
    CHECK(
        SSModifierPressed(@"default", kVK_RightControl, ctrl, &m, 1.4, &last));
    CHECK(
        !SSModifierPressed(@"default", kVK_RightControl, ctrl, &m, 1.5, &last));
    CHECK(
        SSModifierPressed(@"default", kVK_RightControl, ctrl, &m, 2.2, &last));
    CHECK(SSModifierPressed(@"default", kVK_RightOption, alt, &m, 2.3, &last));
    CHECK(
        !SSModifierPressed(@"ctrlRight", kVK_RightOption, alt, &m, 2.4, &last));
    CHECK(!SSModifierPressed(@"altRight", kVK_Option, NX_DEVICELALTKEYMASK, &m,
                             2.5, &last));
    puts("{\"native_registration\":true,\"repeat_and_release\":true,\"stale_"
         "binding_ignored\":true,\"store_failure_kept_binding\":true,"
         "\"modifier_edges\":true}");
    return 0;
  }
}
