#import "reader_darwin.h"

@implementation SSReader {
  AVSpeechSynthesizer *_synth;
  AVSpeechUtterance *_current;
  NSString *_next;
  BOOL _submitted, _stopping;
  void (^_change)(NSString *);
}
- (instancetype)initWithChange:(void (^)(NSString *))change {
  self = [super init];
  if (self)
    _change = [change copy];
  return self;
}
- (BOOL)active {
  return _current != nil;
}
- (void)read:(NSString *)text {
  if (!
      [text
          stringByTrimmingCharactersInSet:NSCharacterSet
                                              .whitespaceAndNewlineCharacterSet]
          .length) {
    if (!self.active)
      _change(@"沒有可朗讀的文字");
    return;
  }
  if (self.active) {
    // Only the latest request may follow a cancellation.
    _next = text;
    [self interrupt];
    return;
  }
  AVSpeechUtterance *utterance =
      [[AVSpeechUtterance alloc] initWithString:text];
  _current = utterance;
  _change(@"準備朗讀");
  dispatch_async(dispatch_get_main_queue(), ^{
    if (self->_current != utterance || self->_stopping)
      return;
    if (!self->_synth) {
      self->_synth = [AVSpeechSynthesizer new];
      self->_synth.delegate = self;
    }
    utterance.voice = [AVSpeechSynthesisVoice voiceWithLanguage:@"zh-TW"];
    self->_submitted = YES;
    [self->_synth speakUtterance:utterance];
  });
}
- (void)interrupt {
  if (_stopping)
    return;
  _stopping = YES;
  _change(@"正在停止朗讀");
  if (_submitted)
    [_synth stopSpeakingAtBoundary:AVSpeechBoundaryImmediate];
  else
    [self ended:_current cancelled:YES];
}
- (void)stop {
  _next = nil;
  if (self.active)
    [self interrupt];
}
- (void)speechSynthesizer:(AVSpeechSynthesizer *)synth
    didStartSpeechUtterance:(AVSpeechUtterance *)utterance {
  dispatch_async(dispatch_get_main_queue(), ^{
    if (self->_current != utterance)
      return;
    if (self->_stopping) {
      // The stop could have arrived before the system started this utterance.
      [synth stopSpeakingAtBoundary:AVSpeechBoundaryImmediate];
    } else {
      self->_change(@"朗讀中");
    }
  });
}
- (void)ended:(AVSpeechUtterance *)utterance cancelled:(BOOL)cancelled {
  dispatch_async(dispatch_get_main_queue(), ^{
    if (self->_current != utterance)
      return;
    BOOL stopped = self->_stopping || cancelled;
    self->_current = nil;
    self->_submitted = NO;
    self->_stopping = NO;
    NSString *next = self->_next;
    self->_next = nil;
    if (next)
      [self read:next];
    else
      self->_change(stopped ? @"已停止朗讀" : @"朗讀完畢");
  });
}
- (void)speechSynthesizer:(AVSpeechSynthesizer *)synth
    didFinishSpeechUtterance:(AVSpeechUtterance *)utterance {
  [self ended:utterance cancelled:NO];
}
- (void)speechSynthesizer:(AVSpeechSynthesizer *)synth
    didCancelSpeechUtterance:(AVSpeechUtterance *)utterance {
  [self ended:utterance cancelled:YES];
}
@end
