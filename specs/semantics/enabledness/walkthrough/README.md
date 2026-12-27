# Enabledness.fizz, built up in six steps

Each file adds one idea to the one before; the last step of the walkthrough
is `../Enabledness.fizz`. `step5.fizz` FAILS on purpose: it checks the 0.x
flag at every yield, and the counterexample shows why the carry in
`step6.fizz` is needed.

```
./fizz specs/semantics/enabledness/walkthrough/step1.fizz   # PASSED
./fizz specs/semantics/enabledness/walkthrough/step2.fizz   # PASSED
./fizz specs/semantics/enabledness/walkthrough/step3.fizz   # PASSED
./fizz specs/semantics/enabledness/walkthrough/step4.fizz   # PASSED
./fizz specs/semantics/enabledness/walkthrough/step5.fizz   # FAILED (on purpose)
./fizz specs/semantics/enabledness/walkthrough/step6.fizz   # PASSED
```
